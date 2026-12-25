package workflow_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/analytics/posthog"
	"github.com/liverty-music/backend/internal/infrastructure/messaging"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

// payTime is when the Order of [paidOrder] was paid.
var payTime = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func paidOrder() messaging.Announcement {
	return messaging.Announcement{Payload: &entityv1.Order{
		Id:            &entityv1.OrderId{Value: "order-1"},
		UserId:        &entityv1.UserId{Value: "019a0000-0000-7000-8000-0000000000f1"},
		TicketStockId: &entityv1.TicketStockId{Value: "stock-1"},
		TicketCount:   1,
		Amount:        5000,
		Currency:      "JPY",
		Source:        &entityv1.Order_CheckoutId{CheckoutId: &entityv1.CheckoutId{Value: "checkout-1"}},
		PayTime:       timestamppb.New(payTime),
	}}
}

// trackOrderPaid returns the receiver that forwards paid Orders to client.
func trackOrderPaid(t *testing.T, client usecase.AnalyticsClient, logger *logging.Logger) usecase.Receiver {
	t.Helper()
	metrics := ucmocks.NewMockAnalyticsConsumerMetrics(t)
	metrics.EXPECT().RecordMessage(mock.Anything, mock.Anything).Maybe()
	metrics.EXPECT().RecordLag(mock.Anything, mock.Anything).Maybe()
	stocks := entitymocks.NewMockTicketStockRepository(t)
	stocks.EXPECT().Get(mock.Anything, mock.Anything, mock.Anything).Return(&entity.TicketStock{ID: "stock-1", EventID: "event-1"}, nil).Maybe()
	c := event.NewAnalyticsConsumer(client, metrics, entitymocks.NewMockOrderRepository(t), stocks, logger)
	return usecase.Receiver{Name: "track", Subjects: []string{entity.SubjectOrderPaid}, Queue: usecase.AnalyticsQueue,
		Receive: usecase.ReceiveInStep(c.HandleOrderPaid)}
}

// @spec components/infrastructure/backend/process/event-delivery "Product analytics unreachable for an hour"
func TestReceiver_AnalyticsUnreachable(t *testing.T) {
	restore := workflow.ShortenStepRetries(10*time.Millisecond, 20*time.Millisecond)
	defer restore()
	dsn, pool := deliveryDatabase(t)
	logger, _ := newLogger(t)
	box := newInbox()

	var mu sync.Mutex
	var reachable bool
	var failed, recorded []usecase.AnalyticsEvent
	client := ucmocks.NewMockAnalyticsClient(t)
	client.EXPECT().CaptureAndWait(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, e usecase.AnalyticsEvent) error {
		mu.Lock()
		defer mu.Unlock()
		if !reachable {
			failed = append(failed, e)
			return apperr.New(codes.Unavailable, "cannot be reached")
		}
		recorded = append(recorded, e)
		return nil
	})
	startDeliveries(t, dsn, box.receiver("confirm", entity.SubjectOrderPaid), trackOrderPaid(t, client, logger))
	announce(t, pool, entity.SubjectOrderPaid, paidOrder())

	box.waitFor(t, "confirm", 1)
	id := box.of("confirm")[0].ID
	ended(t, pool, "receive:confirm:"+id, "SUCCESS")
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(failed) >= 12 // as often as an hour of doubling intervals tries
	}, waitLimit, 10*time.Millisecond, "the event is sent again while product analytics cannot be reached")
	mu.Lock()
	assert.Empty(t, recorded, "the confirmation did not wait for product analytics")
	reachable = true
	mu.Unlock()

	ended(t, pool, "receive:track:"+id, "SUCCESS")
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, recorded, 1)
	assert.Equal(t, id, recorded[0].UUID)
	assert.True(t, payTime.Equal(recorded[0].Time), "the time it was paid: %s", recorded[0].Time)
	for _, e := range failed {
		assert.Equal(t, recorded[0], e, "product analytics keeps one of the events with one UUID and time")
	}
}

// @spec components/infrastructure/backend/process/event-delivery "Product analytics refuses an event"
func TestReceiver_AnalyticsRefuses(t *testing.T) {
	dsn, pool := deliveryDatabase(t)
	logger, _ := newLogger(t)
	box := newInbox()
	client := ucmocks.NewMockAnalyticsClient(t)
	client.EXPECT().CaptureAndWait(mock.Anything, mock.Anything).Return(apperr.New(codes.Internal, "posthog dropped the event")).Once()
	_, logs := startWorkerWithLogs(t, dsn, func(rt *workflow.Runtime) {
		require.NoError(t, di.RegisterReceivers(rt, []usecase.Receiver{box.receiver("other", entity.SubjectOrderPaid), trackOrderPaid(t, client, logger)}))
	})
	announce(t, pool, entity.SubjectOrderPaid, paidOrder())

	box.waitFor(t, "other", 1)
	id := "receive:track:" + box.of("other")[0].ID
	ended(t, pool, id, "ERROR")
	reportedForAdmin(t, dsn, logs, id)
}

// The worker stops while a receiver waits for the answer of product analytics,
// which accepts the event of the next worker.
//
// @spec components/infrastructure/backend/process/structured-logging "Normal shutdown"
func TestReceiver_StoppedWhileItWaitsForAnalytics(t *testing.T) {
	dsn, pool := deliveryDatabase(t)
	logger, receiverLogs := newLogger(t)
	box := newInbox()
	var asked atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		asked.Add(1)
		<-release
	}))
	t.Cleanup(server.Close)
	sdkLogger, _ := newLogger(t)
	silent, err := posthog.New(server.URL, "phc_test", "workflow-worker", "v1", sdkLogger)
	require.NoError(t, err)
	t.Cleanup(func() { _ = silent.Close() })
	t.Cleanup(func() { close(release) })

	rt, logs := startWorkerWithLogs(t, dsn, func(rt *workflow.Runtime) {
		require.NoError(t, di.RegisterReceivers(rt, []usecase.Receiver{box.receiver("other", entity.SubjectOrderPaid), trackOrderPaid(t, silent, logger)}))
	})
	workflow.ShortenDrain(rt, 100*time.Millisecond)
	announce(t, pool, entity.SubjectOrderPaid, paidOrder())
	box.waitFor(t, "other", 1)
	id := box.of("other")[0].ID
	ended(t, pool, "receive:other:"+id, "SUCCESS")
	require.Eventually(t, func() bool { return asked.Load() > 0 }, waitLimit, 10*time.Millisecond)

	require.NoError(t, rt.Close())
	require.Eventually(t, func() bool { return receiverLogs.String() != "" }, waitLimit, 10*time.Millisecond, "the stop ends the wait")
	assert.NotContains(t, receiverLogs.String(), `"level":"ERROR"`)
	assert.NotContains(t, logs.String(), `"level":"ERROR"`)

	client := ucmocks.NewMockAnalyticsClient(t)
	client.EXPECT().CaptureAndWait(mock.Anything, mock.MatchedBy(func(e usecase.AnalyticsEvent) bool { return e.UUID == id })).Return(nil).Once()
	startDeliveries(t, dsn, box.receiver("other", entity.SubjectOrderPaid), trackOrderPaid(t, client, logger))
	ended(t, pool, "receive:track:"+id, "SUCCESS")
}

func TestReceiver_ArtistImage(t *testing.T) {
	restore := workflow.ShortenStepRetries(10*time.Millisecond, 20*time.Millisecond)
	defer restore()
	const mbid = "11111111-1111-1111-1111-111111111111"
	newArtist := messaging.Announcement{Payload: &entityv1.Artist{Id: &entityv1.ArtistId{Value: "artist-1"}, Mbid: &entityv1.Mbid{Value: mbid}}}
	// start returns the worker's log and the id of the receiver's workflow, whose
	// SyncArtistImage asks resolver and stores in artists.
	start := func(t *testing.T, artists entity.ArtistRepository, resolver entity.ArtistImageResolver) (dsn string, logs *syncBuffer, wait func(status string) string) {
		t.Helper()
		dsn, pool := deliveryDatabase(t)
		logger, _ := newLogger(t)
		box := newInbox()
		images := event.NewArtistImageConsumer(usecase.NewArtistImageSyncUseCase(artists, resolver, time.Now, logger), logger)
		_, logs = startWorkerWithLogs(t, dsn, func(rt *workflow.Runtime) {
			require.NoError(t, di.RegisterReceivers(rt, []usecase.Receiver{
				box.receiver("other", entity.SubjectArtistCreated),
				{Name: "image", Subjects: []string{entity.SubjectArtistCreated}, Queue: usecase.ArtistLookupQueue, Receive: images.Receive},
			}))
		})
		announce(t, pool, entity.SubjectArtistCreated, newArtist)
		return dsn, logs, func(status string) string {
			box.waitFor(t, "other", 1)
			id := "receive:image:" + box.of("other")[0].ID
			ended(t, pool, id, status)
			return id
		}
	}

	// @spec components/usecase/artist/sync-artist-image "Run fails"
	t.Run("an unavailable catalog is asked again", func(t *testing.T) {
		fanart := &entity.Fanart{}
		resolver := entitymocks.NewMockArtistImageResolver(t)
		resolver.EXPECT().ResolveImages(mock.Anything, mbid).Return(nil, apperr.New(codes.Unavailable, "not now")).Twice()
		resolver.EXPECT().ResolveImages(mock.Anything, mbid).Return(fanart, nil).Once()
		artists := entitymocks.NewMockArtistRepository(t)
		artists.EXPECT().UpdateFanart(mock.Anything, "artist-1", mbid, fanart, mock.Anything).Return(nil).Once()

		_, _, wait := start(t, artists, resolver)

		wait("SUCCESS")
	})

	// @spec components/usecase/artist/sync-artist-image "Run fails for another reason"
	t.Run("another failure is reported", func(t *testing.T) {
		resolver := entitymocks.NewMockArtistImageResolver(t)
		resolver.EXPECT().ResolveImages(mock.Anything, mbid).Return(nil, apperr.New(codes.PermissionDenied, "refused")).Once()

		dsn, logs, wait := start(t, entitymocks.NewMockArtistRepository(t), resolver)

		reportedForAdmin(t, dsn, logs, wait("ERROR"))
	})
}

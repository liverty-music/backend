package workflow_test

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"

	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/messaging"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

// protoPayloads is an Encoder for payloads that are Protobuf messages already.
type protoPayloads struct{}

func (protoPayloads) Encode(_ string, payload any) (proto.Message, error) {
	return payload.(proto.Message), nil
}

// followOf is an announcement about user.
func followOf(user string) messaging.Announcement {
	return messaging.Announcement{Payload: &entityv1.Follow{UserId: &entityv1.UserId{Value: user}}, Subject: user}
}

// announce records announcements of subject together in one committed
// transaction, as one operation of an API server does.
func announce(t *testing.T, pool *pgxpool.Pool, subject string, as ...messaging.Announcement) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return messaging.NewAnnouncer(protoPayloads{}).RecordAll(ctx, tx, subject, as)
	}))
}

// inbox holds the announcements the receivers of a test handled.
type inbox struct {
	mu   sync.Mutex
	got  map[string][]entity.Announcement
	ping chan struct{}
}

func newInbox() *inbox {
	return &inbox{got: map[string][]entity.Announcement{}, ping: make(chan struct{}, 10000)}
}

func (b *inbox) add(receiver string, a entity.Announcement) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.got[receiver] = append(b.got[receiver], a)
	b.ping <- struct{}{}
}

func (b *inbox) of(receiver string) []entity.Announcement {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]entity.Announcement(nil), b.got[receiver]...)
}

// waitFor waits until receiver handled n announcements.
func (b *inbox) waitFor(t *testing.T, receiver string, n int) {
	t.Helper()
	deadline := time.After(waitLimit)
	for len(b.of(receiver)) < n {
		select {
		case <-b.ping:
		case <-time.After(100 * time.Millisecond):
		case <-deadline:
			t.Fatalf("%s handled %d of %d announcements", receiver, len(b.of(receiver)), n)
		}
	}
}

// receiver returns the row of a receiver that adds what it handles to b.
func (b *inbox) receiver(name string, subjects ...string) usecase.Receiver {
	return usecase.Receiver{Name: name, Subjects: subjects, Queue: usecase.DeliveryQueue,
		Receive: usecase.ReceiveInStep(func(_ context.Context, a entity.Announcement) error {
			b.add(name, a)
			return nil
		})}
}

func startDeliveries(t *testing.T, dsn string, receivers ...usecase.Receiver) *workflow.Runtime {
	t.Helper()
	return startDeliveriesWith(t, dsn, func(*workflow.Runtime) {}, receivers...)
}

// startDeliveriesWith is startDeliveries for a worker that configure changes
// before it is launched.
func startDeliveriesWith(t *testing.T, dsn string, configure func(*workflow.Runtime), receivers ...usecase.Receiver) *workflow.Runtime {
	t.Helper()
	return startWorker(t, dsn, func(rt *workflow.Runtime) {
		configure(rt)
		require.NoError(t, di.RegisterReceivers(rt, receivers))
	})
}

// deliveryDatabase returns a database with the migrated schema dbos, whose
// function record_announcements the announcements are recorded with.
func deliveryDatabase(t *testing.T) (string, *pgxpool.Pool) {
	t.Helper()
	dsn := testutil.NewDatabase(t).URL("app")
	return dsn, newPool(t, dsn)
}

// ended waits until the workflow id has status.
func ended(t *testing.T, pool *pgxpool.Pool, id, status string) {
	t.Helper()
	require.Eventually(t, func() bool {
		var got string
		err := pool.QueryRow(context.Background(), `SELECT status FROM dbos.workflow_status WHERE workflow_uuid = $1`, id).Scan(&got)
		return err == nil && got == status
	}, waitLimit, 50*time.Millisecond, "%s is %s", id, status)
}

// reportedForAdmin runs the report of failed workflows and waits until it names
// the workflow id.
func reportedForAdmin(t *testing.T, dsn string, logs *syncBuffer, id string) {
	t.Helper()
	_, err := workflow.TriggerSchedule(newClient(t, dsn), workflow.ReportScheduleName)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return strings.Contains(logs.String(), workflow.LogKeyWorkflowNeedsAdmin) && strings.Contains(logs.String(), id)
	}, waitLimit, 50*time.Millisecond, "%s is reported for an admin", id)
}

// @spec components/infrastructure/backend/process/event-delivery "Process stops before delivery"
func TestDelivery_ReachesEachReceiverUnderOneID(t *testing.T) {
	t.Parallel()
	dsn, pool := deliveryDatabase(t)
	box := newInbox()
	// Recorded while no worker runs.
	announce(t, pool, "FOLLOW.created", followOf("u1"))

	startDeliveries(t, dsn, box.receiver("first", "FOLLOW.created"), box.receiver("second", "FOLLOW.created"), box.receiver("other", "ORDER.paid"))

	box.waitFor(t, "first", 1)
	box.waitFor(t, "second", 1)
	first, second := box.of("first")[0], box.of("second")[0]
	assert.Equal(t, first, second, "both get the same announcement")
	assert.Equal(t, "FOLLOW.created", first.Subject)
	assert.Equal(t, "u1", first.About)
	var follow entityv1.Follow
	require.NoError(t, proto.Unmarshal(first.Payload, &follow))
	assert.Equal(t, "u1", follow.GetUserId().GetValue())
	ended(t, pool, "deliver-announcement:"+first.ID, "SUCCESS")
	ended(t, pool, "receive:first:"+first.ID, "SUCCESS")
	assert.Empty(t, box.of("other"))
}

// @spec components/infrastructure/backend/process/event-delivery "One receiver keeps failing"
func TestDelivery_OneReceiverKeepsFailing(t *testing.T) {
	t.Parallel()
	dsn, pool := deliveryDatabase(t)
	box := newInbox()
	failing := usecase.Receiver{Name: "failing", Subjects: []string{"FOLLOW.created"}, Queue: usecase.DeliveryQueue,
		Receive: usecase.ReceiveInStep(func(context.Context, entity.Announcement) error {
			return apperr.New(codes.Unavailable, "not now")
		})}
	startDeliveries(t, dsn, failing, box.receiver("other", "FOLLOW.created"))

	announce(t, pool, "FOLLOW.created", followOf("u1"))
	box.waitFor(t, "other", 1)
	announce(t, pool, "FOLLOW.created", followOf("u2"))
	box.waitFor(t, "other", 2)

	ended(t, pool, "receive:failing:"+box.of("other")[0].ID, "PENDING")
}

// The worker is held between the starts of the two receivers by a lock the
// second start waits for, and is stopped there.
//
// @spec components/infrastructure/backend/process/event-delivery "Worker stops between two receivers"
func TestDelivery_WorkerStopsBetweenTwoReceivers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn, pool := deliveryDatabase(t)
	_, err := pool.Exec(ctx, `
		CREATE FUNCTION app.hold_second() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_advisory_xact_lock(42); RETURN NEW; END $$;
		CREATE TRIGGER hold_second BEFORE INSERT ON dbos.workflow_status
		FOR EACH ROW WHEN (NEW.name = 'receive:second') EXECUTE FUNCTION app.hold_second()`)
	require.NoError(t, err)
	holder, err := pool.Begin(ctx)
	require.NoError(t, err)
	_, err = holder.Exec(ctx, `SELECT pg_advisory_xact_lock(42)`)
	require.NoError(t, err)

	box := newInbox()
	table := []usecase.Receiver{box.receiver("first", "FOLLOW.created"), box.receiver("second", "FOLLOW.created")}
	stopped := startDeliveries(t, dsn, table...)
	workflow.ShortenDrain(stopped, 100*time.Millisecond)
	announce(t, pool, "FOLLOW.created", followOf("u1"))
	box.waitFor(t, "first", 1)
	id := box.of("first")[0].ID
	ended(t, pool, "receive:first:"+id, "SUCCESS")
	require.Empty(t, box.of("second"))
	_ = stopped.Close()
	require.NoError(t, holder.Rollback(ctx))
	ended(t, pool, "deliver-announcement:"+id, "PENDING")

	startDeliveries(t, dsn, table...)

	ended(t, pool, "deliver-announcement:"+id, "SUCCESS")
	ended(t, pool, "receive:second:"+id, "SUCCESS")
	assert.Len(t, box.of("first"), 1)
	assert.Len(t, box.of("second"), 1)
}

// @spec components/infrastructure/backend/process/event-delivery "Event newer than the worker"
func TestDelivery_EventNewerThanTheWorker(t *testing.T) {
	t.Parallel()
	dsn, pool := deliveryDatabase(t)
	box := newInbox()
	old := startDeliveries(t, dsn, box.receiver("known", "FOLLOW.created"))
	announce(t, pool, "NEW.event", followOf("u1"))
	announce(t, pool, "FOLLOW.created", followOf("u2"))
	box.waitFor(t, "known", 1)
	var id string
	require.Eventually(t, func() bool {
		return pool.QueryRow(context.Background(), `
			SELECT s.workflow_uuid FROM dbos.workflow_status s JOIN dbos.workflow_input i USING (workflow_uuid)
			WHERE s.status = 'PENDING' AND i.inputs LIKE '%NEW.event%'`).Scan(&id) == nil
	}, waitLimit, 50*time.Millisecond, "the old worker took the announcement and keeps it")
	require.NoError(t, old.Close())

	startDeliveries(t, dsn, box.receiver("known", "FOLLOW.created"), box.receiver("new", "NEW.event"))

	box.waitFor(t, "new", 1)
	ended(t, pool, id, "SUCCESS")
	assert.Len(t, box.of("new"), 1)
}

// A worker of the release before the receivers reads every stored queue, the
// new ones too, and so takes announcements it has no workflow for.
func TestDelivery_PreviousReleaseWorkerLosesNoAnnouncement(t *testing.T) {
	t.Parallel()
	const announcements = 5
	dsn, pool := deliveryDatabase(t)
	box := newInbox()
	table := []usecase.Receiver{box.receiver("first", "FOLLOW.created"), box.receiver("second", "FOLLOW.created")}
	require.NoError(t, startDeliveries(t, dsn, table...).Close()) // stores the queues

	previous := startWorker(t, dsn, func(*workflow.Runtime) {})
	for i := range announcements {
		announce(t, pool, "FOLLOW.created", followOf(fmt.Sprint("u", i)))
	}
	var taken int
	testutil.Eventually(t, func() bool {
		require.NoError(t, pool.QueryRow(context.Background(),
			`SELECT count(*) FROM dbos.workflow_status WHERE name = 'deliver-announcement' AND status <> 'ENQUEUED'`).Scan(&taken))
		return taken == announcements
	}, 10*time.Second, 100*time.Millisecond, "the previous worker takes them")
	require.NoError(t, previous.Close())
	require.Empty(t, box.of("first"))

	startDeliveries(t, dsn, table...)

	box.waitFor(t, "first", announcements)
	box.waitFor(t, "second", announcements)
	testutil.Eventually(t, func() bool {
		var left int
		require.NoError(t, pool.QueryRow(context.Background(),
			`SELECT count(*) FROM dbos.workflow_status WHERE name NOT LIKE '%workflows%' AND status <> 'SUCCESS'`).Scan(&left))
		return left == 0
	}, waitLimit, 100*time.Millisecond, "every delivery ends")
	assert.Len(t, box.of("first"), announcements, "each once")
	assert.Len(t, box.of("second"), announcements, "each once")
}

// @spec components/infrastructure/backend/process/event-delivery "Paid Order after a large draw"
func TestDelivery_OneAnnouncementDoesNotWaitForAList(t *testing.T) {
	t.Parallel()
	dsn, pool := deliveryDatabase(t)
	box := newInbox()
	list := make([]messaging.Announcement, 1000)
	for i := range list {
		list[i] = followOf(fmt.Sprint("u", i))
	}
	announce(t, pool, "LOTTERY_ENTRY.lost", list...)
	announce(t, pool, "ORDER.paid", followOf("buyer"))

	startDeliveries(t, dsn, box.receiver("draw", "LOTTERY_ENTRY.lost"), box.receiver("paid", "ORDER.paid"))

	box.waitFor(t, "paid", 1)
	assert.Less(t, len(box.of("draw")), 100, "the paid Order did not wait for the 1,000 results")
}

// @spec components/infrastructure/backend/process/event-delivery "Handling times out"
// @spec components/infrastructure/backend/process/event-delivery "Database unreachable for an hour"
func TestDelivery_FailureForTheMomentIsTriedAgain(t *testing.T) {
	t.Parallel()
	for name, code := range map[string]codes.Code{"unavailable": codes.Unavailable, "deadline exceeded": codes.DeadlineExceeded} {
		t.Run(name, func(t *testing.T) {
			dsn, pool := deliveryDatabase(t)
			box := newInbox()
			failures := 12 // as often as an hour of doubling intervals tries
			flaky := usecase.Receiver{Name: "flaky", Subjects: []string{"ORDER.paid"}, Queue: usecase.DeliveryQueue,
				Receive: usecase.ReceiveInStep(func(_ context.Context, a entity.Announcement) error {
					if failures > 0 {
						failures--
						return apperr.New(code, "not now")
					}
					box.add("flaky", a)
					return nil
				})}
			startDeliveriesWith(t, dsn, shortRetries(10*time.Millisecond, 20*time.Millisecond), flaky)
			announce(t, pool, "ORDER.paid", followOf("u1"))

			box.waitFor(t, "flaky", 1)
			ended(t, pool, "receive:flaky:"+box.of("flaky")[0].ID, "SUCCESS")
			assert.Zero(t, failures)
			assert.Len(t, box.of("flaky"), 1)
		})
	}
}

// @spec components/infrastructure/backend/process/event-delivery "Announcement that cannot be read"
func TestDelivery_AnnouncementThatCannotBeReadIsReported(t *testing.T) {
	t.Parallel()
	dsn, pool := deliveryDatabase(t)
	box := newInbox()
	unreadable := usecase.Receiver{Name: "reader", Subjects: []string{"ORDER.paid"}, Queue: usecase.DeliveryQueue,
		Receive: usecase.ReceiveInStep(func(_ context.Context, a entity.Announcement) error {
			box.add("tried", a)
			return apperr.New(codes.InvalidArgument, "the announcement names no record")
		})}
	rt, logs := startWorkerWithLogs(t, dsn, func(rt *workflow.Runtime) {
		require.NoError(t, di.RegisterReceivers(rt, []usecase.Receiver{unreadable}))
	})
	defer func() { _ = rt.Close() }()
	announce(t, pool, "ORDER.paid", followOf("u1"))
	box.waitFor(t, "tried", 1)
	id := "receive:reader:" + box.of("tried")[0].ID
	ended(t, pool, id, "ERROR")
	assert.Len(t, box.of("tried"), 1, "it is not tried again")

	reportedForAdmin(t, dsn, logs, id)
}

// @spec components/infrastructure/backend/process/trace-propagation "Receiver continues the announcer's trace"
func TestDelivery_CarriesTheTraceOfTheWork(t *testing.T) {
	recorder := recordParentBased(t)
	dsn, pool := deliveryDatabase(t)
	box := newInbox()
	startDeliveries(t, dsn, box.receiver("first", "FOLLOW.created"))

	ctx, work := otel.Tracer("test").Start(context.Background(), "follow an artist")
	require.NoError(t, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return messaging.NewAnnouncer(protoPayloads{}).Record(ctx, tx, "FOLLOW.created", followOf("u1"))
	}))
	work.End()

	box.waitFor(t, "first", 1)
	ended(t, pool, "receive:first:"+box.of("first")[0].ID, "SUCCESS")
	spans := map[string]string{}
	require.Eventually(t, func() bool {
		for _, s := range recorder.Ended() {
			spans[s.Name()] = s.SpanContext().TraceID().String()
		}
		return spans["workflow receive:first"] != ""
	}, waitLimit, 50*time.Millisecond)
	want := work.SpanContext().TraceID().String()
	assert.Equal(t, want, spans["workflow deliver-announcement"])
	assert.Equal(t, want, spans["workflow receive:first"])
	assert.Equal(t, want, spans["step handle"])
}

// A receiver that announces while it handles an announcement does so in a step
// of its workflow: the second announcement is stored with the step, once, and
// carries the same trace on.
//
// @spec components/infrastructure/backend/process/trace-propagation "Two hops"
func TestDelivery_AnnouncementMadeByAReceiver(t *testing.T) {
	recorder := recordParentBased(t)
	dsn, pool := deliveryDatabase(t)
	box := newInbox()
	announcer := messaging.NewAnnouncer(protoPayloads{})
	repository := rdb.NewTracedPool(pool, "test", "localhost")
	first := usecase.Receiver{Name: "first", Subjects: []string{"ORDER.paid"}, Queue: usecase.DeliveryQueue,
		Receive: usecase.ReceiveInTransaction(func(ctx context.Context, a entity.Announcement) error {
			tx, err := repository.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := announcer.Record(ctx, tx, "FOLLOW.created", followOf(a.About)); err != nil {
				return err
			}
			return tx.Commit(ctx)
		})}
	startDeliveries(t, dsn, first, box.receiver("second", "FOLLOW.created"))

	ctx, work := otel.Tracer("test").Start(context.Background(), "pay an order")
	require.NoError(t, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return announcer.Record(ctx, tx, "ORDER.paid", followOf("u1"))
	}))
	work.End()

	box.waitFor(t, "second", 1)
	ended(t, pool, "receive:second:"+box.of("second")[0].ID, "SUCCESS")
	require.Eventually(t, func() bool {
		for _, s := range recorder.Ended() {
			if s.Name() == "workflow receive:second" {
				return assert.Equal(t, work.SpanContext().TraceID(), s.SpanContext().TraceID())
			}
		}
		return false
	}, waitLimit, 50*time.Millisecond)
	assert.Len(t, box.of("second"), 1)
}

// @spec components/infrastructure/backend/process/trace-propagation "Event without trace context"
func TestDelivery_AnnouncementWithoutTrace(t *testing.T) {
	recorder := recordParentBased(t)
	dsn, pool := deliveryDatabase(t)
	box := newInbox()
	startDeliveries(t, dsn, box.receiver("first", "FOLLOW.created"))

	announce(t, pool, "FOLLOW.created", followOf("u1"))

	box.waitFor(t, "first", 1)
	assert.Empty(t, box.of("first")[0].Trace)
	require.Eventually(t, func() bool {
		for _, s := range recorder.Ended() {
			if s.Name() == "workflow receive:first" {
				return s.SpanContext().IsValid()
			}
		}
		return false
	}, waitLimit, 50*time.Millisecond, "the handling is recorded in a trace")
}

// @spec components/infrastructure/backend/process/trace-propagation "Redelivered event"
func TestDelivery_TriedAgainInTheSameTrace(t *testing.T) {
	recordParentBased(t)
	dsn, pool := deliveryDatabase(t)
	traces := make(chan string, 10)
	receiver := usecase.Receiver{Name: "first", Subjects: []string{"FOLLOW.created"}, Queue: usecase.DeliveryQueue,
		Receive: usecase.ReceiveInStep(func(ctx context.Context, _ entity.Announcement) error {
			traces <- trace.SpanContextFromContext(ctx).TraceID().String()
			if len(traces) < 2 {
				return apperr.New(codes.Unavailable, "not now")
			}
			return nil
		})}
	startDeliveriesWith(t, dsn, shortRetries(10*time.Millisecond, 20*time.Millisecond), receiver)
	ctx, work := otel.Tracer("test").Start(context.Background(), "follow an artist")
	defer work.End()
	require.NoError(t, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return messaging.NewAnnouncer(protoPayloads{}).Record(ctx, tx, "FOLLOW.created", followOf("u1"))
	}))

	require.Eventually(t, func() bool { return len(traces) == 2 }, waitLimit, 20*time.Millisecond)
	assert.Equal(t, work.SpanContext().TraceID().String(), <-traces)
	assert.Equal(t, work.SpanContext().TraceID().String(), <-traces)
}

// imagePorts are the ports of the image processing with everything in place
// but the series image process, which answers only when up is set.
func imagePorts(t *testing.T, up *atomic.Bool) usecase.SeriesImageProcessingUseCase {
	t.Helper()
	images, storer, renderer := entitymocks.NewMockSeriesImageRepository(t), ucmocks.NewMockImageStorer(t), entitymocks.NewMockSeriesImageRenderer(t)
	images.EXPECT().Get(mock.Anything, "image").Return(&entity.SeriesImage{ID: "image", OrganizerID: "org"}, nil).Maybe()
	storer.EXPECT().ReadOriginal(mock.Anything, "originals", "org", "image").Return([]byte("jpeg"), nil).Maybe()
	renderer.EXPECT().RenderVariant(mock.Anything, []byte("jpeg"), mock.Anything).RunAndReturn(func(context.Context, []byte, entity.SeriesImageVariant) ([]byte, error) {
		if !up.Load() {
			return nil, apperr.New(codes.Unavailable, "the series image process does not answer")
		}
		return []byte("webp"), nil
	})
	storer.EXPECT().PutVariant(mock.Anything, "served", "org", "image", mock.Anything, "image/webp", []byte("webp")).Return(nil).Maybe()
	images.EXPECT().ReplaceCover(mock.Anything, "series", "image").Return("", nil).Maybe()
	storer.EXPECT().DeleteOriginal(mock.Anything, "originals", "org", "image").Return(nil).Maybe()
	logger, err := logging.New(logging.WithWriter(io.Discard))
	require.NoError(t, err)
	return usecase.NewSeriesImageProcessingUseCase(images, storer, renderer, usecase.StorageBuckets{Internal: "originals", Served: "served"}, logger)
}

func imageReceiver(uc usecase.SeriesImageProcessingUseCase, timeout time.Duration) usecase.Receiver {
	return usecase.Receiver{Name: "process-series-image", Subjects: []string{"SERIES_IMAGE.uploaded"}, Queue: usecase.SeriesImageQueue, Timeout: timeout,
		Receive: func(ctx context.Context, f usecase.Flow, a entity.Announcement) error {
			return uc.RunProcess(ctx, f, "image", a.About)
		}}
}

func uploaded() messaging.Announcement {
	return messaging.Announcement{Payload: &entityv1.SeriesImage{Id: &entityv1.SeriesImageId{Value: "image"}}, Subject: "series"}
}

// @spec components/infrastructure/backend/process/series-image-isolation "Image process stopped"
func TestDelivery_ImageProcessStopped(t *testing.T) {
	t.Parallel()
	dsn, pool := deliveryDatabase(t)
	box := newInbox()
	var up atomic.Bool
	startDeliveriesWith(t, dsn, shortRetries(20*time.Millisecond, 50*time.Millisecond), imageReceiver(imagePorts(t, &up), time.Hour), box.receiver("other", "SERIES_IMAGE.uploaded", "ORDER.paid"))

	announce(t, pool, "SERIES_IMAGE.uploaded", uploaded())
	announce(t, pool, "ORDER.paid", followOf("u1"))
	box.waitFor(t, "other", 2)
	id := "receive:process-series-image:"
	for _, a := range box.of("other") {
		if a.Subject == "SERIES_IMAGE.uploaded" {
			id += a.ID
		}
	}
	ended(t, pool, id, "PENDING")
	up.Store(true)

	ended(t, pool, id, "SUCCESS")
}

// @spec components/infrastructure/backend/process/series-image-isolation "Image process stopped for more than an hour"
func TestDelivery_ImageProcessStoppedPastTheDeadline(t *testing.T) {
	t.Parallel()
	dsn, pool := deliveryDatabase(t)
	var up atomic.Bool
	uc := imagePorts(t, &up)
	rt, logs := startWorkerWithLogs(t, dsn, func(rt *workflow.Runtime) {
		workflow.ShortenStepRetries(rt, 20*time.Millisecond, 50*time.Millisecond)
		require.NoError(t, di.RegisterReceivers(rt, []usecase.Receiver{imageReceiver(uc, 3*time.Second)}))
	})
	defer func() { _ = rt.Close() }()

	announce(t, pool, "SERIES_IMAGE.uploaded", uploaded())
	var id string
	require.Eventually(t, func() bool {
		return pool.QueryRow(context.Background(), `
			SELECT workflow_uuid FROM dbos.workflow_status
			WHERE name = 'receive:process-series-image' AND status IN ('ERROR', 'CANCELLED')`).Scan(&id) == nil
	}, waitLimit, 50*time.Millisecond, "the run ends at its deadline")

	client := newClient(t, dsn)
	_, err := workflow.TriggerSchedule(client, workflow.ReportScheduleName)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return strings.Contains(logs.String(), workflow.LogKeyWorkflowNeedsAdmin) && strings.Contains(logs.String(), id)
	}, waitLimit, 50*time.Millisecond, "the processing is reported for an admin")

	up.Store(true)
	require.NoError(t, client.Resume(context.Background(), id), "an admin runs it again")
	ended(t, pool, id, "SUCCESS")
}

// Every read of a queue is a transaction on the smallest Cloud SQL tier, also
// when nothing waits. Nobody waits for a delivery, so its queues are read once a
// second. They still start as many runs a second as their limits say: a limit
// counted over the whole second between two reads would leave every other read
// without a start.
//
// @spec components/infrastructure/backend/process/durable-workflows "No announcement waits"
func TestDelivery_QueuesAreReadOnceASecond(t *testing.T) {
	t.Parallel()
	dsn, pool := deliveryDatabase(t)
	startDeliveries(t, dsn)

	rows, err := pool.Query(context.Background(), `SELECT name, polling_interval_sec, rate_limit_max, rate_limit_period_sec FROM dbos.queues`)
	require.NoError(t, err)
	type queue struct {
		Interval float64
		Limit    *int
		Period   *float64
	}
	queues := map[string]queue{}
	var (
		name string
		q    queue
	)
	_, err = pgx.ForEachRow(rows, []any{&name, &q.Interval, &q.Limit, &q.Period}, func() error {
		queues[name] = q
		return nil
	})
	require.NoError(t, err)

	for name, starts := range map[string]int{
		usecase.AnnouncementQueue: usecase.AnnouncementQueueStarts,
		usecase.DeliveryQueue:     usecase.DeliveryQueueStarts,
	} {
		q := queues[name]
		assert.InDelta(t, 1, q.Interval, 0, name)
		require.NotNil(t, q.Limit, name)
		assert.Equal(t, starts, *q.Limit, name)
		require.NotNil(t, q.Period, name)
		assert.Less(t, *q.Period, 0.95*q.Interval, "%s: DBOS shortens an interval by up to 5%%", name)
	}
}

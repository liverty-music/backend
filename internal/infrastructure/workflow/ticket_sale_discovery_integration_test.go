package workflow_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/usecase"
)

// discoveryWorker is a worker running the discover-ticket-sales workflow of the
// use case on its queue, with the database and the external search mocked. Each
// artist has one tracked series with no sale, and a recorded search is found by
// the runs after it.
type discoveryWorker struct {
	client *workflow.Client
	dsn    string

	mu       sync.Mutex
	recorded map[string]time.Time
	calls    int
}

func startDiscoveryWorker(t *testing.T, search func(call int) error) *discoveryWorker {
	t.Helper()
	dsn := setupSystemDB(t)
	w := &discoveryWorker{dsn: dsn, recorded: map[string]time.Time{}}

	artists := mocks.NewMockArtistRepository(t)
	artists.EXPECT().Get(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, id string) (*entity.Artist, error) {
		return &entity.Artist{ID: id, Name: id}, nil
	}).Maybe()
	artists.EXPECT().GetOfficialSite(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, id string) (*entity.OfficialSite, error) {
		return &entity.OfficialSite{ArtistID: id, URL: "https://example.com"}, nil
	}).Maybe()
	concerts := mocks.NewMockConcertRepository(t)
	concerts.EXPECT().ListUpcomingByArtist(mock.Anything, mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, id string, now time.Time) ([]*entity.Concert, error) {
			return []*entity.Concert{{ID: "event-" + id, SeriesID: "series-" + id, LocalDate: now.AddDate(0, 1, 0),
				Series: &entity.Series{ID: "series-" + id, Title: "Tour"}}}, nil
		}).Maybe()
	journeys := mocks.NewMockTicketJourneyRepository(t)
	journeys.EXPECT().ListUserIDsTrackingSeries(mock.Anything, mock.Anything).Return([]*entity.SeriesTracker{{UserID: "fan"}}, nil).Maybe()
	sales := mocks.NewMockTicketSaleRepository(t)
	sales.EXPECT().ListBySeries(mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	searches := mocks.NewMockTicketSaleSearchRepository(t)
	searches.EXPECT().ListBySeries(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, ids []string) ([]*entity.TicketSaleSearch, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		var out []*entity.TicketSaleSearch
		for _, id := range ids {
			if at, ok := w.recorded[id]; ok {
				out = append(out, &entity.TicketSaleSearch{SeriesID: id, SearchTime: at})
			}
		}
		return out, nil
	}).Maybe()
	searches.EXPECT().Record(mock.Anything, mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, ids []string, at time.Time) error {
		w.mu.Lock()
		defer w.mu.Unlock()
		for _, id := range ids {
			w.recorded[id] = at
		}
		return nil
	}).Maybe()
	searcher := mocks.NewMockTicketSaleSearcher(t)
	searcher.EXPECT().SearchPublishedSales(mock.Anything, mock.Anything).RunAndReturn(
		func(context.Context, *entity.PublishedSaleSearchInput) ([]*entity.DiscoveredTicketSale, error) {
			w.mu.Lock()
			w.calls++
			call := w.calls
			w.mu.Unlock()
			return nil, search(call)
		}).Maybe()

	logger, _ := newLogger(t)
	uc := usecase.NewTicketSaleDiscoveryUseCase(concerts, artists, sales, searches, journeys, searcher, nil, time.Now, logger)
	startWorker(t, dsn, func(rt *workflow.Runtime) {
		require.NoError(t, rt.RegisterRateLimitedQueue(usecase.TicketSaleSearchQueue, usecase.TicketSaleSearchQueueStarts, usecase.TicketSaleSearchQueuePeriod))
		workflow.Register(rt, usecase.WorkflowDiscoverTicketSales, uc.RunDiscover)
	})
	w.client = newClient(t, dsn)
	return w
}

func (w *discoveryWorker) start(t *testing.T, id, artistID string) {
	t.Helper()
	require.NoError(t, w.client.Start(context.Background(), usecase.WorkflowDiscoverTicketSales, id, usecase.TicketSaleDiscovery{ArtistID: artistID},
		usecase.InOrderOn(usecase.TicketSaleSearchQueue, artistID), usecase.WithTimeout(time.Hour)))
}

func (w *discoveryWorker) searched() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.calls
}

// @spec components/usecase/ticket-sale/discover-on-tracking "Two fans at the same time"
func TestTicketSaleDiscovery_FansTrackingTogetherPayOneSearch(t *testing.T) {
	t.Parallel()
	w := startDiscoveryWorker(t, func(int) error {
		time.Sleep(2 * time.Second) // longer than the queue takes to start the next run
		return nil
	})
	ids := []string{"fan-1", "fan-2", "fan-3"}
	for _, id := range ids {
		w.start(t, id, "artist")
	}

	for _, id := range ids {
		require.NoError(t, w.client.Await(context.Background(), id, waitLimit, nil))
	}
	assert.Equal(t, 1, w.searched(), "the later runs find the search recorded")
}

// @spec components/usecase/ticket-sale/discover-on-tracking "Search fails for the moment"
func TestTicketSaleDiscovery_FailureForTheMomentIsSearchedAgain(t *testing.T) {
	defer workflow.ShortenStepRetries(10*time.Millisecond, 20*time.Millisecond)()
	for _, code := range []codes.Code{codes.Unavailable, codes.DeadlineExceeded} {
		w := startDiscoveryWorker(t, func(call int) error {
			if call == 1 {
				return apperr.New(code, "busy")
			}
			return nil
		})
		w.start(t, "run", "artist")
		require.NoError(t, w.client.Await(context.Background(), "run", waitLimit, nil))
		assert.Equal(t, 2, w.searched())
	}
}

// @spec components/usecase/ticket-sale/discover-on-tracking "Search fails"
func TestTicketSaleDiscovery_SearchIsTriedThreeTimes(t *testing.T) {
	defer workflow.ShortenStepRetries(10*time.Millisecond, 20*time.Millisecond)()
	w := startDiscoveryWorker(t, func(int) error { return apperr.New(codes.Unavailable, "busy") })
	w.start(t, "run", "artist")

	require.ErrorIs(t, w.client.Await(context.Background(), "run", waitLimit, nil), apperr.ErrInternal)
	assert.Equal(t, 3, w.searched())
	assert.Empty(t, w.recorded, "the daily run searches it again")
}

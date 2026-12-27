package workflow_test

import (
	"context"
	"fmt"
	"slices"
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
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

// discoveryWorker is a worker running the discover-ticket-sales workflow of the
// use case on its queue, with the database and the external search mocked. Each
// artist has a tracked series of its own and one all artists share, with no
// sale, and a recorded search is found by the runs after it.
type discoveryWorker struct {
	client *workflow.Client
	dsn    string
	// logs are what the use case and the runtime log.
	logs []*syncBuffer

	mu       sync.Mutex
	recorded map[string]time.Time
	// calls are the series of each search, and signals the outcomes reported.
	calls   [][]string
	signals []string
}

func startDiscoveryWorker(t *testing.T, search func(call int, artistID string) error, configure ...func(*workflow.Runtime)) *discoveryWorker {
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
			var out []*entity.Concert
			for _, series := range []string{"series-" + id, "shared"} {
				out = append(out, &entity.Concert{ID: "event-" + series, SeriesID: series, LocalDate: now.AddDate(0, 1, 0),
					Series: &entity.Series{ID: series, Title: "Tour"}})
			}
			return out, nil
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
		func(_ context.Context, in *entity.PublishedSaleSearchInput) ([]*entity.DiscoveredTicketSale, error) {
			var series []string
			for _, s := range in.Series {
				series = append(series, s.SeriesID)
			}
			w.mu.Lock()
			w.calls = append(w.calls, series)
			call := len(w.calls)
			w.mu.Unlock()
			return nil, search(call, in.ArtistID)
		}).Maybe()

	analytics := ucmocks.NewMockAnalyticsClient(t)
	analytics.EXPECT().Capture(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, e usecase.AnalyticsEvent) error {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.signals = append(w.signals, fmt.Sprint(e.Properties["outcome"], " ", e.Properties["error_code"]))
		return nil
	}).Maybe()

	logger, ucLogs := newLogger(t)
	uc := usecase.NewTicketSaleDiscoveryUseCase(concerts, artists, sales, searches, journeys, searcher, analytics, time.Now, logger)
	_, workerLogs := startWorkerWithLogs(t, dsn, func(rt *workflow.Runtime) {
		for _, c := range configure {
			c(rt)
		}
		require.NoError(t, rt.RegisterRateLimitedQueue(usecase.TicketSaleSearchQueue, usecase.TicketSaleSearchQueueStarts, usecase.TicketSaleSearchQueuePeriod))
		workflow.Register(rt, usecase.WorkflowDiscoverTicketSales, uc.RunDiscover)
	})
	w.logs = []*syncBuffer{ucLogs, workerLogs}
	w.client = newClient(t, dsn)
	return w
}

func (w *discoveryWorker) start(t *testing.T, id string, artistIDs ...string) {
	t.Helper()
	require.NoError(t, w.client.Start(context.Background(), usecase.WorkflowDiscoverTicketSales, "discover-ticket-sales:"+id+":"+artistIDs[0], usecase.TicketSaleDiscovery{RequestID: id, ArtistIDs: artistIDs},
		usecase.InOrderOn(usecase.TicketSaleSearchQueue, artistIDs[0]), usecase.WithTimeout(time.Hour)))
}

// await waits for the run of the request id for the artist and returns the
// error of its search.
func (w *discoveryWorker) await(id, artistID string) (string, error) {
	var out usecase.TicketSaleDiscoveryResult
	err := w.client.Await(context.Background(), "discover-ticket-sales:"+id+":"+artistID, waitLimit, &out)
	return out.SearchError, err
}

// ended waits until the run of the request id for the artist has ended without
// an error, and returns the error of its search.
func (w *discoveryWorker) ended(t *testing.T, id, artistID string) string {
	t.Helper()
	var searchError string
	require.Eventually(t, func() bool {
		var err error
		searchError, err = w.await(id, artistID)
		return err == nil
	}, waitLimit, 100*time.Millisecond, "no admin is told")
	return searchError
}

// requireNoAlert requires the failed tries to be logged at WARNING and nothing
// at ERROR, because each ERROR entry of the worker alerts an admin.
func (w *discoveryWorker) requireNoAlert(t *testing.T) {
	t.Helper()
	for _, logs := range w.logs {
		assert.Contains(t, logs.String(), `"level":"WARN"`)
		assert.NotContains(t, logs.String(), `"level":"ERROR"`)
	}
}

func (w *discoveryWorker) searched() [][]string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.calls)
}

func (w *discoveryWorker) reported() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.signals)
}

// slowly answers a search after longer than the queue takes to start a run.
func slowly(int, string) error {
	time.Sleep(2 * time.Second)
	return nil
}

// @spec components/usecase/ticket-sale/discover-on-tracking "Two fans at the same time"
func TestTicketSaleDiscovery_FansTrackingTogetherPayOneSearch(t *testing.T) {
	t.Parallel()
	w := startDiscoveryWorker(t, slowly)
	ids := []string{"fan-1", "fan-2", "fan-3"}
	for _, id := range ids {
		w.start(t, id, "a")
	}

	for _, id := range ids {
		assert.Empty(t, w.ended(t, id, "a"))
	}
	assert.Equal(t, [][]string{{"series-a", "shared"}}, w.searched(), "the later runs find the search recorded")
}

// @spec components/usecase/ticket-sale/discover-on-tracking "Two performers"
func TestTicketSaleDiscovery_PerformersOfOneSeriesPayItsSearchOnce(t *testing.T) {
	t.Parallel()
	w := startDiscoveryWorker(t, slowly)
	w.start(t, "fan", "a", "b")

	assert.Empty(t, w.ended(t, "fan", "b"))
	assert.Equal(t, [][]string{{"series-a", "shared"}, {"series-b"}}, w.searched())
}

// @spec components/usecase/ticket-sale/discover-on-tracking "One performer's search fails"
func TestTicketSaleDiscovery_FailureOfOnePerformerStopsNoOther(t *testing.T) {
	t.Parallel()
	w := startDiscoveryWorker(t, func(_ int, artistID string) error {
		if artistID == "a" {
			return apperr.New(codes.PermissionDenied, "quota spent")
		}
		return nil
	})
	w.start(t, "fan", "a", "b")

	assert.Contains(t, w.ended(t, "fan", "a"), "quota spent")
	assert.Empty(t, w.ended(t, "fan", "b"))
	assert.Equal(t, [][]string{{"series-a", "shared"}, {"series-b", "shared"}}, w.searched())
	assert.Equal(t, []string{"failed permission_denied", "completed <nil>"}, w.reported())
}

// @spec components/usecase/ticket-sale/discover-on-tracking "Search fails for the moment"
func TestTicketSaleDiscovery_FailureForTheMomentIsSearchedAgain(t *testing.T) {
	t.Parallel()
	for _, code := range []codes.Code{codes.Unavailable, codes.DeadlineExceeded} {
		w := startDiscoveryWorker(t, func(call int, _ string) error {
			if call == 1 {
				return apperr.New(code, "busy")
			}
			return nil
		}, shortRetries(10*time.Millisecond, 20*time.Millisecond))
		w.start(t, "fan", "a")
		assert.Empty(t, w.ended(t, "fan", "a"))
		assert.Len(t, w.searched(), 2)
		assert.Equal(t, []string{"completed <nil>"}, w.reported(), "one signal for the run")
		w.requireNoAlert(t)
	}
}

// @spec components/usecase/ticket-sale/discover-on-tracking "Search fails"
func TestTicketSaleDiscovery_SearchIsTriedThreeTimes(t *testing.T) {
	t.Parallel()
	w := startDiscoveryWorker(t, func(int, string) error { return apperr.New(codes.Unavailable, "busy") }, shortRetries(10*time.Millisecond, 20*time.Millisecond))
	w.start(t, "fan", "a")

	assert.Contains(t, w.ended(t, "fan", "a"), "busy")
	assert.Len(t, w.searched(), 3)
	assert.Empty(t, w.recorded, "the daily run searches it again")
	assert.Equal(t, []string{"failed unavailable"}, w.reported(), "one signal for the run")
	w.requireNoAlert(t)
}

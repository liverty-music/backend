package workflow_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/messaging"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/liverty-music/backend/pkg/config"
)

// failingCreate is the real ConcertRepository whose Create, while fails is
// set, stores the concerts and then fails with Internal.
type failingCreate struct {
	entity.ConcertRepository
	fails atomic.Bool
}

func (r *failingCreate) Create(ctx context.Context, concerts ...*entity.Concert) ([]string, error) {
	ids, err := r.ConcertRepository.Create(ctx, concerts...)
	if err == nil && r.fails.Load() {
		return nil, apperr.New(codes.Internal, "failed after storing the concerts")
	}
	return ids, err
}

// failingFind is the real ConcertSearchRepository whose MarkFound, while fails
// is set, fails with Internal.
type failingFind struct {
	entity.ConcertSearchRepository
	fails atomic.Bool
}

func (r *failingFind) MarkFound(ctx context.Context, artistID string) error {
	if r.fails.Load() {
		return apperr.New(codes.Internal, "the find cannot be recorded")
	}
	return r.ConcertSearchRepository.MarkFound(ctx, artistID)
}

// foundConcerts is an Artist whose found concerts a worker stores with the
// real repositories, and whose searches it runs with a mocked external search.
type foundConcerts struct {
	dsn      string
	db       *rdb.Database
	client   *workflow.Client
	artistID string
	concerts *failingCreate
	searches *failingFind
	// searched counts the calls of the external search, which answers batch.
	searched atomic.Int32
	// at returns the concert use case with the given clock.
	at func(clock usecase.Clock) usecase.ConcertUseCase
}

// batch is a tour of two concerts.
func (c *foundConcerts) batch() []*entity.DiscoveredSeries {
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 60)
	return []*entity.DiscoveredSeries{{Title: "Found Tour", Type: entity.SeriesTypeTour, SourceURL: "https://example.com/found", Events: []*entity.DiscoveredEvent{
		{ListedVenueName: "Found Hall", AdminArea: new("JP-13"), TimeZone: new("Asia/Tokyo"), LocalDate: day},
		{ListedVenueName: "Found Hall", AdminArea: new("JP-13"), TimeZone: new("Asia/Tokyo"), LocalDate: day.AddDate(0, 0, 1)},
	}}}
}

// newFoundConcerts starts the worker. The Artist was last searched 30 days ago
// and its last find is lastFind.
func newFoundConcerts(t *testing.T, lastFind time.Time) *foundConcerts {
	t.Helper()
	ctx := context.Background()
	dsn := setupSystemDB(t)
	parsed, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	logger, _ := newLogger(t)
	db, err := rdb.New(ctx, config.DatabaseConfig{
		Host: parsed.Host, Port: int(parsed.Port), Name: parsed.Database, User: parsed.User,
		SSLMode: "disable", Schema: "app", MaxOpenConns: 4, MaxIdleConns: 1,
		ConnMaxLifetime: 1800, MaxConnIdleTime: 600, HealthCheckPeriod: 60,
	}, true, logger)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	announcer := messaging.NewAnnouncer(pb.NewAnnouncementEncoder())
	c := &foundConcerts{
		dsn: dsn, db: db, client: newClient(t, dsn), artistID: entity.NewID(),
		concerts: &failingCreate{ConcertRepository: rdb.NewConcertRepository(db, announcer)},
		searches: &failingFind{ConcertSearchRepository: rdb.NewConcertSearchRepository(db)},
	}
	_, err = db.Pool.Exec(ctx, `INSERT INTO artists (id, name, mbid, listening_mbid) VALUES ($1, 'Found Artist', $2, $2)`, c.artistID, entity.NewID())
	require.NoError(t, err)
	_, err = db.Pool.Exec(ctx, `INSERT INTO concert_searches (artist_id, search_time, status, last_find_time) VALUES ($1, $2, 'completed', $3)`,
		c.artistID, time.Now().AddDate(0, 0, -30), lastFind)
	require.NoError(t, err)

	places := entitymocks.NewMockVenuePlaceSearcher(t)
	places.EXPECT().SearchPlace(mock.Anything, mock.Anything, mock.Anything).Return([]*entity.VenuePlace{{
		ProviderUserID: "ChIJ-found", Name: "Found Hall", CountryCode: "JP", Coordinates: &entity.Coordinates{Latitude: 35.55, Longitude: 139.75},
	}}, nil).Maybe()
	searcher := entitymocks.NewMockConcertSearcher(t)
	searcher.EXPECT().Search(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(context.Context, *entity.Artist, *entity.OfficialSite, time.Time) ([]*entity.DiscoveredSeries, error) {
			c.searched.Add(1)
			return c.batch(), nil
		}).Maybe()
	metrics := ucmocks.NewMockConcertMetrics(t)
	metrics.EXPECT().RecordConcertSearch(mock.Anything, mock.Anything).Maybe()

	candidates, venues, series := rdb.NewConcertCandidateRepository(db), rdb.NewVenueRepository(db), rdb.NewSeriesRepository(db, announcer)
	c.at = func(clock usecase.Clock) usecase.ConcertUseCase {
		return usecase.NewConcertUseCase(rdb.NewArtistRepository(db, announcer), c.concerts, venues, series, nil, c.searches,
			candidates, rdb.NewRejectedConcertRepository(db), searcher, rdb.NewAreaRepository(db), c.client, metrics, nil,
			usecase.SearchFreshness{CacheTTL: 96 * time.Hour, DiscoveryWindow: 14 * 24 * time.Hour, QuietAfter: 30 * 24 * time.Hour, QuietTTL: 7 * 24 * time.Hour},
			30*time.Second, 70, clock, logger)
	}
	creation := usecase.NewConcertCreationUseCase(candidates, venues, c.concerts, series, c.searches, places, nil, time.Now, logger)
	startWorker(t, dsn, func(rt *workflow.Runtime) {
		require.NoError(t, rt.RegisterRateLimitedQueue(usecase.ConcertSearchQueue, usecase.ConcertSearchQueueStarts, time.Second))
		require.NoError(t, rt.RegisterQueue(usecase.ConcertDiscoveryQueue, usecase.ConcertDiscoveryQueueConcurrency))
		workflow.Register(rt, usecase.WorkflowSearchConcerts, c.at(time.Now).RunSearch)
		workflow.Register(rt, usecase.WorkflowCreateFromDiscovered, creation.RunCreateFromDiscovered)
	})
	return c
}

// store runs create-from-discovered with the batch and returns its failure.
func (c *foundConcerts) store(t *testing.T) error {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, c.client.Start(ctx, usecase.WorkflowCreateFromDiscovered, "the-batch",
		entity.ConcertDiscoveredData{ArtistID: c.artistID, ArtistName: "Found Artist", Series: c.batch()},
		usecase.WithQueue(usecase.ConcertDiscoveryQueue), usecase.WithTimeout(time.Hour)))
	return c.client.Await(ctx, "the-batch", waitLimit, &struct{}{})
}

// stored returns how many concerts of the Artist are stored.
func (c *foundConcerts) stored(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, c.db.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM concert_artists WHERE artist_id = $1`, c.artistID).Scan(&n))
	return n
}

// lastFind returns the last find time of the Artist's ConcertSearch.
func (c *foundConcerts) lastFind(t *testing.T) time.Time {
	t.Helper()
	s, err := c.searches.GetByArtistID(context.Background(), c.artistID)
	require.NoError(t, err)
	return s.LastFindTime
}

// ended returns how many runs of the workflow name ended in status.
func (c *foundConcerts) ended(t *testing.T, name, status string) int {
	t.Helper()
	var n int
	require.NoError(t, c.db.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM dbos.workflow_status WHERE name = $1 AND status = $2`, name, status).Scan(&n))
	return n
}

// The find is kept together with the concerts of the batch, or not at all.
func TestCreateFromDiscovered_RecordsTheFindWithTheBatch(t *testing.T) {
	t.Parallel()
	before := time.Now().AddDate(0, 0, -20).Truncate(time.Microsecond)

	// @spec components/usecase/concert/create-from-discovered "Batch completes"
	t.Run("a batch that completes", func(t *testing.T) {
		t.Parallel()
		c := newFoundConcerts(t, before)
		start := time.Now()

		require.NoError(t, c.store(t))

		assert.Equal(t, 2, c.stored(t))
		assert.WithinRange(t, c.lastFind(t), start, time.Now())
	})

	// @spec components/usecase/concert/create-from-discovered "Batch fails"
	// @spec components/usecase/concert/create-from-discovered "An admin runs a failed batch again"
	t.Run("a batch that fails, and its second run", func(t *testing.T) {
		t.Parallel()
		c := newFoundConcerts(t, before)
		c.concerts.fails.Store(true)

		require.Error(t, c.store(t))

		assert.Zero(t, c.stored(t))
		assert.True(t, before.Equal(c.lastFind(t)), "the last find time is unchanged")

		c.concerts.fails.Store(false)
		secondRun := time.Now()
		id, err := c.client.Fork(context.Background(), "the-batch", 0)
		require.NoError(t, err)
		require.NoError(t, c.client.Await(context.Background(), id, waitLimit, &struct{}{}))

		assert.Equal(t, 2, c.stored(t))
		assert.WithinRange(t, c.lastFind(t), secondRun, time.Now())
	})

	// @spec components/usecase/concert/create-from-discovered "The find cannot be recorded"
	t.Run("a find that cannot be recorded", func(t *testing.T) {
		t.Parallel()
		c := newFoundConcerts(t, before)
		c.searches.fails.Store(true)

		require.Error(t, c.store(t))

		assert.Zero(t, c.stored(t))
		assert.True(t, before.Equal(c.lastFind(t)), "the last find time is unchanged")
	})
}

// The Artist is searched again although its last search handed on concerts.
//
// @spec components/usecase/concert/search-new-concerts "The found concerts could not be stored"
func TestConcertSearch_SearchedAgainWhenTheBatchFailed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now()
	c := newFoundConcerts(t, now.AddDate(0, 0, -15))
	c.concerts.fails.Store(true)
	_, err := c.at(time.Now).SearchNewConcerts(ctx, c.artistID, usecase.SearchTriggerDaily)
	require.NoError(t, err)
	testutil.Eventually(t, func() bool {
		return c.ended(t, usecase.WorkflowSearchConcerts, "SUCCESS") == 1 && c.ended(t, usecase.WorkflowCreateFromDiscovered, "ERROR") == 1
	}, waitLimit, 100*time.Millisecond)
	require.EqualValues(t, 1, c.searched.Load())

	fiveDaysLater := func() time.Time { return now.AddDate(0, 0, 5) }
	started, err := c.at(fiveDaysLater).SearchNewConcerts(ctx, c.artistID, usecase.SearchTriggerDaily)

	require.NoError(t, err)
	require.True(t, started, "a new search starts")

	testutil.Eventually(t, func() bool { return c.ended(t, usecase.WorkflowSearchConcerts, "SUCCESS") == 2 }, waitLimit, 100*time.Millisecond)
	assert.EqualValues(t, 2, c.searched.Load())
}

// beforeThePatch is the engine as a release without the patch used it.
type beforeThePatch struct{ usecase.Flow }

func (beforeThePatch) Patched(context.Context, string) (bool, error) { return false, nil }

// A run that recorded the find at the hand-on, before the release that records
// it with the batch, replays that step and completes.
func TestConcertSearch_RunOfTheReleaseBeforeCompletes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := setupSystemDB(t)
	searchTime := time.Now().Truncate(time.Microsecond)
	artist := &entity.Artist{ID: "artist-1", Name: "Artist", MBID: "11111111-1111-1111-1111-111111111111"}

	ending := make(chan struct{}, 1)
	var released atomic.Bool
	var finds, ends atomic.Int32
	artists := entitymocks.NewMockArtistRepository(t)
	artists.EXPECT().Get(mock.Anything, mock.Anything).Return(artist, nil).Maybe()
	artists.EXPECT().GetOfficialSite(mock.Anything, mock.Anything).Return(nil, apperr.ErrNotFound).Maybe()
	searches := entitymocks.NewMockConcertSearchRepository(t)
	searches.EXPECT().GetByArtistID(mock.Anything, mock.Anything).Return(&entity.ConcertSearch{
		ArtistID: artist.ID, SearchTime: searchTime, Status: entity.ConcertSearchStatusPending,
	}, nil).Maybe()
	searches.EXPECT().MarkFound(mock.Anything, artist.ID).RunAndReturn(func(context.Context, string) error {
		finds.Add(1)
		return nil
	}).Maybe()
	searches.EXPECT().UpdateStatus(mock.Anything, artist.ID, mock.Anything, entity.ConcertSearchStatusCompleted).
		RunAndReturn(func(ctx context.Context, _ string, _ time.Time, _ entity.ConcertSearchStatus) error {
			if !released.Load() {
				// The worker of the release before stops here.
				ending <- struct{}{}
				<-ctx.Done()
				return ctx.Err()
			}
			ends.Add(1)
			return nil
		}).Maybe()
	concerts := entitymocks.NewMockConcertRepository(t)
	concerts.EXPECT().ListUpcomingByArtist(mock.Anything, mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	candidates := entitymocks.NewMockConcertCandidateRepository(t)
	candidates.EXPECT().ListPendingDedupKeysByArtist(mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	rejected := entitymocks.NewMockRejectedConcertRepository(t)
	rejected.EXPECT().ListByArtist(mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	searcher := entitymocks.NewMockConcertSearcher(t)
	searcher.EXPECT().Search(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return((&foundConcerts{}).batch(), nil).Once()
	metrics := ucmocks.NewMockConcertMetrics(t)
	metrics.EXPECT().RecordConcertSearch(mock.Anything, mock.Anything).Maybe()
	logger, _ := newLogger(t)
	uc := usecase.NewConcertUseCase(artists, concerts, nil, nil, nil, searches, candidates, rejected, searcher, nil, nil,
		metrics, nil, usecase.SearchFreshness{}, 30*time.Second, 70, time.Now, logger)
	worker := func(search func(context.Context, usecase.Flow, usecase.ConcertSearchAttempt) (struct{}, error)) *workflow.Runtime {
		return startWorker(t, dsn, func(rt *workflow.Runtime) {
			require.NoError(t, rt.RegisterQueue(usecase.ConcertDiscoveryQueue, usecase.ConcertDiscoveryQueueConcurrency))
			workflow.Register(rt, usecase.WorkflowSearchConcerts, search)
			workflow.Register(rt, usecase.WorkflowCreateFromDiscovered,
				func(context.Context, usecase.Flow, entity.ConcertDiscoveredData) (struct{}, error) {
					return struct{}{}, nil
				})
		})
	}

	old := worker(func(ctx context.Context, f usecase.Flow, in usecase.ConcertSearchAttempt) (struct{}, error) {
		return uc.RunSearch(ctx, beforeThePatch{f}, in)
	})
	client := newClient(t, dsn)
	require.NoError(t, client.Start(ctx, usecase.WorkflowSearchConcerts, "old-search",
		usecase.ConcertSearchAttempt{ArtistID: artist.ID, SearchTime: searchTime, Trigger: usecase.SearchTriggerDaily, Attempt: 1},
		usecase.WithTimeout(time.Hour)))
	waitFor(t, ending, "the end of the search to be recorded")
	workflow.ShortenDrain(old, time.Second)
	require.NoError(t, old.Close())
	released.Store(true)

	worker(uc.RunSearch)

	require.NoError(t, client.Await(ctx, "old-search", waitLimit, &struct{}{}))
	assert.EqualValues(t, 1, finds.Load(), "the recorded step does not run again")
	assert.EqualValues(t, 1, ends.Load())
}

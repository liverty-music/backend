package rdb_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// knownPlaces resolves the venues it lists, all of them in Japan, and no
// other.
type knownPlaces map[string]*entity.VenuePlace

func (p knownPlaces) SearchPlace(_ context.Context, name, _ string) ([]*entity.VenuePlace, error) {
	if place, ok := p[name]; ok {
		found := *place
		found.CountryCode = "JP"
		return []*entity.VenuePlace{&found}, nil
	}
	return nil, nil
}

// discoveredRowCounts returns the Events, Series and ConcertCandidates of
// artistID.
func discoveredRowCounts(t *testing.T, db *rdb.Database, artistID string) (events, series, candidates int) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, db.Pool.QueryRow(ctx,
		`SELECT count(*) FROM concert_artists WHERE artist_id = $1`, artistID).Scan(&events))
	require.NoError(t, db.Pool.QueryRow(ctx,
		`SELECT count(DISTINCT e.series_id) FROM events e JOIN concert_artists ca ON ca.event_id = e.id WHERE ca.artist_id = $1`, artistID).Scan(&series))
	require.NoError(t, db.Pool.QueryRow(ctx,
		`SELECT count(*) FROM concert_candidates WHERE artist_id = $1`, artistID).Scan(&candidates))
	return events, series, candidates
}

// transactionFlow runs a workflow's steps at once as inlineFlow does, and a
// transaction step in a transaction of db, as the engine does: what the step
// writes is stored only when it ends well.
type transactionFlow struct {
	inlineFlow
	db *rdb.Database
}

func (f transactionFlow) Transaction(ctx context.Context, _ string, fn func(context.Context) ([]byte, error), _ ...usecase.StepOption) ([]byte, error) {
	var out []byte
	err := pgx.BeginFunc(ctx, f.db.Pool, func(tx pgx.Tx) error {
		var err error
		out, err = fn(rdb.WithStepTx(ctx, tx))
		return err
	})
	return out, err
}

// createFromDiscovered runs the create-from-discovered workflow of the batch.
func createFromDiscovered(ctx context.Context, db *rdb.Database, uc usecase.ConcertCreationUseCase, batch entity.ConcertDiscoveredData) error {
	_, err := uc.RunCreateFromDiscovered(ctx, transactionFlow{db: db}, batch)
	return err
}

// unmarkedSearches fails to record a find, the last write of a batch.
type unmarkedSearches struct{ entity.ConcertSearchRepository }

var errUnmarked = errors.New("test: the find was not recorded")

func (unmarkedSearches) MarkFound(context.Context, string) error { return errUnmarked }

// TestCreateFromDiscovered_FailedBatch fails a batch after its last Event was
// written, against the real repositories.
//
// @spec components/usecase/concert/create-from-discovered "Batch fails part way"
// @spec components/usecase/concert/create-from-discovered "Batch fails after a Venue was created"
func TestCreateFromDiscovered_FailedBatch(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	logger, err := logging.New()
	require.NoError(t, err)

	artistID := seedArtist(t, db, "Failed Band", uuid.NewV4().String())
	placeID := "ChIJ-failed-" + uuid.NewV7().String()
	start := timeOfDayAt(9, 0)
	batch := entity.ConcertDiscoveredData{ArtistID: artistID, ArtistName: "Failed Band", Series: []*entity.DiscoveredSeries{{
		Title: "Failed Tour", Type: entity.SeriesTypeTour, SourceURL: "https://example.com/failed",
		Events: []*entity.DiscoveredEvent{
			{ListedVenueName: "Listed Hall", AdminArea: new("JP-13"), TimeZone: new("Asia/Tokyo"), LocalDate: time.Date(2027, 5, 1, 0, 0, 0, 0, time.UTC), StartTime: &start},
		},
	}}}
	run := func(searches entity.ConcertSearchRepository) error {
		return createFromDiscovered(ctx, db, usecase.NewConcertCreationUseCase(
			rdb.NewConcertCandidateRepository(db),
			rdb.NewVenueRepository(db),
			rdb.NewConcertRepository(db, testAnnouncer),
			rdb.NewSeriesRepository(db, testAnnouncer),
			searches,
			knownPlaces{"Listed Hall": {ProviderUserID: placeID, Name: "Listed Hall", Coordinates: &entity.Coordinates{Latitude: 35.55, Longitude: 139.75}}},
			nil, time.Now, logger,
		), batch)
	}
	stored := func() (events, venues int) {
		t.Helper()
		events, _, _ = discoveredRowCounts(t, db, artistID)
		require.NoError(t, db.Pool.QueryRow(ctx,
			`SELECT count(*) FROM venues WHERE google_place_id = $1`, placeID).Scan(&venues))
		return events, venues
	}

	require.ErrorIs(t, run(unmarkedSearches{rdb.NewConcertSearchRepository(db)}), errUnmarked)
	events, venues := stored()
	assert.Zero(t, events, "no Event of a failed batch is stored")
	assert.Zero(t, venues, "no Venue of a failed batch is stored")

	// The same batch stores both when nothing fails.
	require.NoError(t, run(rdb.NewConcertSearchRepository(db)))
	events, venues = stored()
	assert.Equal(t, 1, events)
	assert.Equal(t, 1, venues)
}

// TestCreateFromDiscovered_ProcessedAgain runs the workflow twice
// over the same batch, as a create-from-discovered workflow tried again after
// a failure does, against the real repositories.
//
// @spec components/usecase/concert/create-from-discovered "Processed again after a failure"
func TestCreateFromDiscovered_ProcessedAgain(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	logger, err := logging.New()
	require.NoError(t, err)

	artistID := seedArtist(t, db, "Rerun Band", uuid.NewV4().String())
	suffix := uuid.NewV7().String()
	places := knownPlaces{
		"Zepp Haneda": {ProviderUserID: "ChIJ-haneda-" + suffix, Name: "Zepp Haneda", Coordinates: &entity.Coordinates{Latitude: 35.55, Longitude: 139.75}},
		"Zepp Namba":  {ProviderUserID: "ChIJ-namba-" + suffix, Name: "Zepp Namba", Coordinates: &entity.Coordinates{Latitude: 34.65, Longitude: 135.49}},
	}
	uc := usecase.NewConcertCreationUseCase(
		rdb.NewConcertCandidateRepository(db),
		rdb.NewVenueRepository(db),
		rdb.NewConcertRepository(db, testAnnouncer),
		rdb.NewSeriesRepository(db, testAnnouncer),
		rdb.NewConcertSearchRepository(db),
		places, nil, time.Now, logger,
	)
	day := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	start, nextStart := timeOfDayAt(9, 0), timeOfDayAt(10, 0)
	batch := func() entity.ConcertDiscoveredData {
		return entity.ConcertDiscoveredData{ArtistID: artistID, ArtistName: "Rerun Band", Series: []*entity.DiscoveredSeries{{
			Title: "Rerun Tour", Type: entity.SeriesTypeTour, SourceURL: "https://example.com/rerun",
			Events: []*entity.DiscoveredEvent{
				{ListedVenueName: "Zepp Haneda", AdminArea: new("JP-13"), TimeZone: new("Asia/Tokyo"), LocalDate: day, StartTime: &start},
				{ListedVenueName: "Zepp Namba", AdminArea: new("JP-27"), TimeZone: new("Asia/Tokyo"), LocalDate: day.AddDate(0, 0, 2), StartTime: &nextStart},
				{ListedVenueName: "Unknown Hall", AdminArea: new("JP-13"), TimeZone: new("Asia/Tokyo"), LocalDate: day.AddDate(0, 0, 4)},
			},
		}}}
	}

	require.NoError(t, createFromDiscovered(ctx, db, uc, batch()))
	events, series, candidates := discoveredRowCounts(t, db, artistID)
	require.Equal(t, []int{2, 1, 1}, []int{events, series, candidates}, "the first run publishes two events of one series and stages one")

	require.NoError(t, createFromDiscovered(ctx, db, uc, batch()))
	events, series, candidates = discoveredRowCounts(t, db, artistID)
	assert.Equal(t, []int{2, 1, 1}, []int{events, series, candidates}, "nothing is added a second time")
}

// unsearchable fails the test when a venue is looked up in the map catalog.
type unsearchable struct{ t *testing.T }

func (u unsearchable) SearchPlace(_ context.Context, name, _ string) ([]*entity.VenuePlace, error) {
	u.t.Errorf("the map catalog was asked for %q", name)
	return nil, nil
}

// TestCreateFromDiscovered_StagedAtVenueFoundByName discovers a concert that
// collides at a Venue found by its listed name, twice, against the real
// repositories.
//
// @spec components/usecase/concert/create-from-discovered "Staged at a Venue found by its name"
func TestCreateFromDiscovered_StagedAtVenueFoundByName(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	logger, err := logging.New()
	require.NoError(t, err)

	first := seedArtist(t, db, "First Band", uuid.NewV4().String())
	second := seedArtist(t, db, "Second Band", uuid.NewV4().String())
	placeID := "ChIJ-hall-" + uuid.NewV7().String()
	listed := "Named Hall"
	venues := rdb.NewVenueRepository(db)
	_, err = venues.Create(ctx, &entity.Venue{
		ID: entity.NewID(), Name: listed, ListedVenueName: &listed,
		AdminArea: new("JP-13"), TimeZone: new("Asia/Tokyo"), GooglePlaceID: &placeID,
	})
	require.NoError(t, err)

	candidates := rdb.NewConcertCandidateRepository(db)
	uc := usecase.NewConcertCreationUseCase(
		candidates, venues,
		rdb.NewConcertRepository(db, testAnnouncer),
		rdb.NewSeriesRepository(db, testAnnouncer),
		rdb.NewConcertSearchRepository(db),
		unsearchable{t}, nil, time.Now, logger,
	)
	day := time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC)
	start := timeOfDayAt(9, 0)
	discover := func(artistID, title string, startTime *entity.TimeOfDay) {
		t.Helper()
		require.NoError(t, createFromDiscovered(ctx, db, uc, entity.ConcertDiscoveredData{
			ArtistID: artistID, ArtistName: title, Series: []*entity.DiscoveredSeries{{
				Title: title, Type: entity.SeriesTypeSingle, SourceURL: "https://example.com/staged",
				Events: []*entity.DiscoveredEvent{
					{ListedVenueName: listed, AdminArea: new("JP-13"), TimeZone: new("Asia/Tokyo"), LocalDate: day, StartTime: startTime},
				},
			}},
		}))
	}
	pending := func() []*entity.ConcertCandidate {
		t.Helper()
		all, err := candidates.ListPending(ctx)
		require.NoError(t, err)
		var of []*entity.ConcertCandidate
		for _, c := range all {
			if c.ArtistID == second {
				of = append(of, c)
			}
		}
		return of
	}

	// The first Artist's concert holds the date; the second one's, with no
	// start time, collides with it.
	discover(first, "First Live", &start)
	discover(second, "Second Live", nil)
	staged := pending()
	require.Len(t, staged, 1)
	require.NotNil(t, staged[0].ResolvedPlaceID)
	assert.Equal(t, placeID, *staged[0].ResolvedPlaceID)

	discover(second, "Second Live, renamed", nil)
	again := pending()
	require.Len(t, again, 1, "no second ConcertCandidate is stored")
	assert.Equal(t, staged[0].ID, again[0].ID)
	assert.Equal(t, "Second Live, renamed", again[0].Title, "the ConcertCandidate is refreshed")
}

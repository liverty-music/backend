package rdb_test

import (
	"context"
	"math"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"uuid"
)

// visibilityFixture builds the catalog rows the Concert read tests need:
// venues, artists, discovered events and first-party events in any state.
type visibilityFixture struct {
	// db is the database of the test.
	db    *rdb.Database
	t     *testing.T
	ctx   context.Context
	repo  *rdb.ConcertRepository
	orgID string
	today time.Time
}

func newVisibilityFixture(t *testing.T, db *rdb.Database) *visibilityFixture {
	t.Helper()
	cleanTables(t, db)
	return &visibilityFixture{
		db:    db,
		t:     t,
		ctx:   context.Background(),
		repo:  rdb.NewConcertRepository(db, testAnnouncer),
		orgID: seedOrganizer(t, db),
		today: todayInTokyo(),
	}
}

func (f *visibilityFixture) exec(sql string, args ...any) {
	f.t.Helper()
	_, err := f.db.Pool.Exec(f.ctx, sql, args...)
	require.NoError(f.t, err, sql)
}

// venue inserts a venue in adminArea, at lat/lng when given.
func (f *visibilityFixture) venue(adminArea string, lat, lng *float64) string {
	f.t.Helper()
	id := entity.NewID()
	f.exec(`INSERT INTO venues (id, name, admin_area, time_zone, latitude, longitude, coordinates_fetch_time) VALUES ($1, $2, $3, (SELECT COALESCE(a.time_zone, (SELECT time_zone FROM country_time_zones WHERE country_code = a.country_code ORDER BY time_zone LIMIT 1)) FROM areas a WHERE a.code = $3), $4, $5, CASE WHEN $4::float8 IS NULL THEN NULL ELSE now() END)`,
		id, "Hall "+id[len(id)-6:], adminArea, lat, lng)
	return id
}

func (f *visibilityFixture) artist() string {
	f.t.Helper()
	return seedArtist(f.t, f.db, "Band "+uuid.NewV7().String()[30:], uuid.NewV4().String())
}

// event inserts one concert of the series at the venue on day (days from
// today), in the given state ("" for a discovered event), performed by the
// artists.
func (f *visibilityFixture) event(seriesID, venueID string, day int, state string, artistIDs ...string) string {
	f.t.Helper()
	return f.eventOn(seriesID, venueID, f.today.AddDate(0, 0, day), state, artistIDs...)
}

// eventOn is event with the local date given as a date.
func (f *visibilityFixture) eventOn(seriesID, venueID string, date time.Time, state string, artistIDs ...string) string {
	f.t.Helper()
	id := entity.NewID()
	var st *string
	if state != "" && state != "DRAFT" {
		st = &state
	}
	f.exec(`INSERT INTO events (id, series_id, venue_id, local_event_date, publish_state, per_account_limit) VALUES ($1, $2, $3, $4, $5::event_publish_state, CASE WHEN $5::event_publish_state IS NULL THEN NULL ELSE 4 END)`,
		id, seriesID, venueID, date, st)
	f.exec(`INSERT INTO concerts (event_id) VALUES ($1)`, id)
	for _, a := range artistIDs {
		f.exec(`INSERT INTO concert_artists (event_id, artist_id) VALUES ($1, $2)`, id, a)
	}
	if state == "DRAFT" {
		turnIntoDraft(f.t, f.db, id)
	}
	return id
}

func (f *visibilityFixture) discoveredSeries() string {
	f.t.Helper()
	id := entity.NewID()
	f.exec(`INSERT INTO series (id, title, type) VALUES ($1, 'Found Tour', 'TOUR')`, id)
	return id
}

func (f *visibilityFixture) firstPartySeries(visibility entity.SeriesVisibility) string {
	f.t.Helper()
	id := entity.NewID()
	f.exec(`INSERT INTO series (id, title, type, organizer_id, visibility) VALUES ($1, 'Organizer Tour', 'TOUR', $2, $3)`,
		id, f.orgID, string(visibility))
	return id
}

func (f *visibilityFixture) follower(artistIDs ...string) string {
	f.t.Helper()
	userID := seedUser(f.t, f.db, uuid.NewV7().String()+"@example.test", uuid.NewV7().String())
	for _, a := range artistIDs {
		f.exec(`INSERT INTO followed_artists (user_id, artist_id) VALUES ($1, $2)`, userID, a)
	}
	return userID
}

func concertIDs(concerts []*entity.Concert) []string {
	ids := make([]string, len(concerts))
	for i, c := range concerts {
		ids[i] = c.ID
	}
	return ids
}

func eventIDs(events []*entity.Event) []string {
	ids := make([]string, len(events))
	for i, e := range events {
		ids[i] = e.ID
	}
	return ids
}

func sorted(ids []string) []string {
	out := append([]string(nil), ids...)
	sort.Strings(out)
	return out
}

// TestConcertReads_NoDraftOrCancelledLeak runs every read of the Concert
// repository and the event publish port against one catalog holding a
// discovered event, a PUBLISHED event of a PUBLIC series, a PUBLISHED event of
// an UNLISTED series, a DRAFT and a CANCELLED event of that PUBLIC series and
// a DRAFT event at the discovered event's slot, and asserts the exact id set
// each one returns (design D4). A read method added to either interface
// without a row here fails the test.
func TestConcertReads_NoDraftOrCancelledLeak(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	f := newVisibilityFixture(t, db)
	eventState := rdb.NewEventPublishStateRepository(db)

	lat, lng := 35.6, 139.7
	venueID := f.venue("JP-13", &lat, &lng)
	artistID := f.artist()
	userID := f.follower(artistID)
	public := f.firstPartySeries(entity.SeriesVisibilityPublic)
	unlisted := f.firstPartySeries(entity.SeriesVisibilityUnlisted)

	discovered := f.event(f.discoveredSeries(), venueID, 10, "", artistID)
	published := f.event(public, venueID, 11, "PUBLISHED", artistID)
	unlistedPub := f.event(unlisted, venueID, 12, "PUBLISHED", artistID)
	draft := f.event(public, venueID, 13, "DRAFT", artistID)
	cancelled := f.event(public, venueID, 14, "CANCELLED", artistID)

	all := []string{discovered, published, unlistedPub, draft, cancelled}
	dates := make([]time.Time, 0, 5)
	for day := 10; day <= 14; day++ {
		dates = append(dates, f.today.AddDate(0, 0, day))
	}
	fanVisible := []string{discovered, published}
	catalog := []string{discovered, published, unlistedPub, cancelled}
	// The reads that decide whether two records are one concert also see the
	// events only their Organizer knows.
	found := []string{discovered, published, unlistedPub, cancelled, draft}

	reads := map[string]struct {
		read func(t *testing.T) []string
		want []string
	}{
		"ListByArtist": {func(t *testing.T) []string {
			got, err := f.repo.ListByArtist(f.ctx, artistID)
			require.NoError(t, err)
			return concertIDs(got)
		}, fanVisible},
		"ListUpcomingByArtist": {func(t *testing.T) []string {
			got, err := f.repo.ListUpcomingByArtist(f.ctx, artistID, time.Now())
			require.NoError(t, err)
			return concertIDs(got)
		}, fanVisible},
		"ListByFollower": {func(t *testing.T) []string {
			got, err := f.repo.ListByFollower(f.ctx, userID, &f.today)
			require.NoError(t, err)
			return concertIDs(got)
		}, fanVisible},
		"ListByArtists": {func(t *testing.T) []string {
			got, err := f.repo.ListByArtists(f.ctx, []string{artistID})
			require.NoError(t, err)
			return concertIDs(got)
		}, fanVisible},
		"ListByLocation": {func(t *testing.T) []string {
			got, err := f.repo.ListByLocation(f.ctx, &entity.GeoLocation{AdminArea: "JP-13", Point: &entity.Coordinates{Latitude: lat, Longitude: lng}}, dates[0], dates[4])
			require.NoError(t, err)
			return concertIDs(got)
		}, fanVisible},
		"ListByIDs": {func(t *testing.T) []string {
			got, err := f.repo.ListByIDs(f.ctx, all)
			require.NoError(t, err)
			return concertIDs(got)
		}, catalog},
		"List": {func(t *testing.T) []string {
			got, err := f.repo.List(f.ctx)
			require.NoError(t, err)
			return concertIDs(got)
		}, catalog},
		"ListCatalogByArtist": {func(t *testing.T) []string {
			got, err := f.repo.ListCatalogByArtist(f.ctx, artistID)
			require.NoError(t, err)
			return concertIDs(got)
		}, catalog},
		"FindEventsByVenueAndDate": {func(t *testing.T) []string {
			venues := make([]string, len(dates))
			for i := range venues {
				venues[i] = venueID
			}
			got, err := f.repo.FindEventsByVenueAndDate(f.ctx, venues, dates)
			require.NoError(t, err)
			return concertIDs(got)
		}, found},
		"FindEventsByArtistAndDate": {func(t *testing.T) []string {
			got, err := f.repo.FindEventsByArtistAndDate(f.ctx, artistID, dates)
			require.NoError(t, err)
			return concertIDs(got)
		}, found},
		"ListEventsBySeries": {func(t *testing.T) []string {
			got, err := f.repo.ListEventsBySeries(f.ctx, public)
			require.NoError(t, err)
			return eventIDs(got)
		}, []string{published, cancelled}},
		"IsEventPublished": {func(t *testing.T) []string {
			var ids []string
			for _, id := range all {
				ok, err := eventState.IsEventPublished(f.ctx, id)
				require.NoError(t, err)
				if ok {
					ids = append(ids, id)
				}
			}
			return ids
		}, []string{published, unlistedPub}},
		"GetEventOrganizerID": {func(t *testing.T) []string {
			var ids []string
			for _, id := range all {
				org, err := eventState.GetEventOrganizerID(f.ctx, id)
				require.NoError(t, err)
				if org != nil {
					ids = append(ids, id)
				}
			}
			return ids
		}, []string{published, unlistedPub, draft, cancelled}},
	}

	t.Run("every read method of the Concert repository and the event publish port is covered", func(t *testing.T) {
		for _, iface := range []reflect.Type{
			reflect.TypeFor[entity.ConcertRepository](),
			reflect.TypeFor[usecase.EventPublishStatePort](),
		} {
			for method := range iface.Methods() {
				name := method.Name
				if strings.HasPrefix(name, "List") || strings.HasPrefix(name, "Find") ||
					strings.HasPrefix(name, "Get") || strings.HasPrefix(name, "Is") {
					_, ok := reads[name]
					assert.True(t, ok, "%s.%s reads events but has no row in this test", iface.Name(), name)
				}
			}
		}
	})

	for name, r := range reads {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, sorted(r.want), sorted(r.read(t)))
		})
	}

	t.Run("Prepared event not returned by id", func(t *testing.T) {
		// @spec components/entity/concert "Prepared event not returned by id"
		got, err := f.repo.ListByIDs(f.ctx, []string{draft})
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("Discovery finds a prepared event", func(t *testing.T) {
		// @spec components/entity/concert "Discovery finds a prepared event"
		g := newVisibilityFixture(t, db)
		v := g.venue("JP-13", nil, nil)
		a := g.artist()
		prepared := g.event(g.firstPartySeries(entity.SeriesVisibilityPublic), v, 20, "DRAFT", a)
		start := timeOfDayAt(9, 0)
		g.exec(`UPDATE events SET draft_local_start_time = '09:00' WHERE id = $1`, prepared)
		found := g.discoveredSeries()

		_, err := g.repo.Create(g.ctx, &entity.Concert{
			ID: entity.NewID(), SeriesID: found, VenueID: v, LocalDate: g.today.AddDate(0, 0, 20), StartTime: &start,
			Series: &entity.Series{ID: found}, Artists: []*entity.Artist{{ID: a}},
		})
		require.NoError(t, err)

		events, err := g.repo.FindEventsByVenueAndDate(g.ctx, []string{v}, []time.Time{g.today.AddDate(0, 0, 20)})
		require.NoError(t, err)
		require.Len(t, events, 1, "no second event is stored")
		assert.Equal(t, prepared, events[0].ID)
		assert.Equal(t, found, events[0].SeriesID, "it is now in the catalog")
		var draftSeries *string
		require.NoError(t, db.Pool.QueryRow(g.ctx, `SELECT draft_series_id::text FROM events WHERE id = $1`, prepared).Scan(&draftSeries))
		assert.NotNil(t, draftSeries, "the Organizer's preparation is kept")
	})
}

func TestConcertRepository_List_PublishState(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	t.Run("return a CANCELLED organizer concert as CANCELLED", func(t *testing.T) {
		// @spec components/entity/concert/list "Cancelled Organizer concert included"
		f := newVisibilityFixture(t, db)
		id := f.event(f.firstPartySeries(entity.SeriesVisibilityPublic), f.venue("JP-13", nil, nil), 5, "CANCELLED", f.artist())

		got, err := f.repo.List(f.ctx)

		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, id, got[0].ID)
		assert.True(t, got[0].HasPublishState(entity.PublishStateCancelled))
	})

	t.Run("leave out a pending concert candidate", func(t *testing.T) {
		// @spec components/entity/concert/list "Concert candidate excluded"
		f := newVisibilityFixture(t, db)
		f.exec(`INSERT INTO concert_candidates (id, artist_id, series_id, title, local_date, listed_venue_name) VALUES ($1, $2, $3, 'Pending', $4, 'Somewhere')`,
			entity.NewID(), f.artist(), f.discoveredSeries(), f.today.AddDate(0, 0, 5))

		got, err := f.repo.List(f.ctx)

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("return an empty list for an empty catalog", func(t *testing.T) {
		// @spec components/entity/concert/list "Empty catalog"
		f := newVisibilityFixture(t, db)

		got, err := f.repo.List(f.ctx)

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("leave out the DRAFT event of a published series", func(t *testing.T) {
		// @spec components/entity/concert/list "Draft event excluded"
		f := newVisibilityFixture(t, db)
		s := f.firstPartySeries(entity.SeriesVisibilityPublic)
		v := f.venue("JP-13", nil, nil)
		pub := f.event(s, v, 5, "PUBLISHED", f.artist())
		f.event(s, v, 6, "DRAFT", f.artist())

		got, err := f.repo.List(f.ctx)

		require.NoError(t, err)
		assert.Equal(t, []string{pub}, concertIDs(got))
	})
}

func TestConcertRepository_ListByArtist_Visibility(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	t.Run("return past and upcoming concerts, the past one first", func(t *testing.T) {
		// @spec components/entity/concert/list-by-artist "Past and upcoming"
		f := newVisibilityFixture(t, db)
		a, v, s := f.artist(), f.venue("JP-13", nil, nil), f.discoveredSeries()
		past := f.event(s, v, -3, "", a)
		future := f.event(s, v, 3, "", a)

		all, err := f.repo.ListByArtist(f.ctx, a)

		require.NoError(t, err)
		assert.Equal(t, []string{past, future}, concertIDs(all))
	})

	t.Run("return the Venue with its coordinates", func(t *testing.T) {
		// @spec components/entity/concert/list-by-artist "Venue with coordinates"
		f := newVisibilityFixture(t, db)
		a := f.artist()
		lat, lng := 35.6895, 139.6917
		f.event(f.discoveredSeries(), f.venue("JP-13", &lat, &lng), 3, "", a)

		got, err := f.repo.ListByArtist(f.ctx, a)

		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, &entity.Coordinates{Latitude: lat, Longitude: lng}, got[0].Venue.Coordinates)
	})

	t.Run("leave out a DRAFT organizer concert", func(t *testing.T) {
		// @spec components/entity/concert/list-by-artist "Draft Organizer concert excluded"
		f := newVisibilityFixture(t, db)
		a := f.artist()
		f.event(f.firstPartySeries(entity.SeriesVisibilityPublic), f.venue("JP-13", nil, nil), 3, "DRAFT", a)

		got, err := f.repo.ListByArtist(f.ctx, a)

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("fail with InvalidArgument when no artist is given", func(t *testing.T) {
		// @spec components/entity/concert/list-by-artist "Missing artist"
		f := newVisibilityFixture(t, db)

		_, err := f.repo.ListByArtist(f.ctx, "")

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	t.Run("return an empty list for an artist with no concert", func(t *testing.T) {
		// @spec components/entity/concert/list-by-artist "No concerts"
		f := newVisibilityFixture(t, db)

		got, err := f.repo.ListByArtist(f.ctx, f.artist())

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("return only the PUBLISHED date of a tour with DRAFT and CANCELLED dates", func(t *testing.T) {
		// @spec components/entity/concert/list-by-artist "Draft and cancelled dates of a published tour excluded"
		f := newVisibilityFixture(t, db)
		a, v, s := f.artist(), f.venue("JP-13", nil, nil), f.firstPartySeries(entity.SeriesVisibilityPublic)
		pub := f.event(s, v, 3, "PUBLISHED", a)
		f.event(s, v, 4, "DRAFT", a)
		f.event(s, v, 5, "CANCELLED", a)

		got, err := f.repo.ListByArtist(f.ctx, a)

		require.NoError(t, err)
		assert.Equal(t, []string{pub}, concertIDs(got))
	})
}

func TestConcertRepository_ListUpcomingByArtist(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	t.Run("leave out a past concert", func(t *testing.T) {
		// @spec components/entity/concert/list-upcoming-by-artist "Past concert left out"
		f := newVisibilityFixture(t, db)
		a, v, s := f.artist(), f.venue("JP-13", nil, nil), f.discoveredSeries()
		f.event(s, v, -3, "", a)
		future := f.event(s, v, 3, "", a)

		got, err := f.repo.ListUpcomingByArtist(f.ctx, a, time.Now())

		require.NoError(t, err)
		assert.Equal(t, []string{future}, concertIDs(got))
	})

	t.Run("return a concert held today", func(t *testing.T) {
		// @spec components/entity/concert/list-upcoming-by-artist "Concert today"
		f := newVisibilityFixture(t, db)
		a := f.artist()
		today := f.event(f.discoveredSeries(), f.venue("JP-13", nil, nil), 0, "", a)

		got, err := f.repo.ListUpcomingByArtist(f.ctx, a, time.Now())

		require.NoError(t, err)
		assert.Equal(t, []string{today}, concertIDs(got))
	})

	t.Run("leave out yesterday's concert when the new day has begun at the venue but not in UTC", func(t *testing.T) {
		// @spec components/entity/concert/list-upcoming-by-artist "Yesterday's concert early in the morning"
		f := newVisibilityFixture(t, db)
		a, v, s := f.artist(), f.venue("JP-13", nil, nil), f.discoveredSeries()
		f.eventOn(s, v, time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC), "", a)
		next := f.eventOn(s, v, time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC), "", a)
		// 2026-11-10 23:30 UTC is 2026-11-11 08:30 at the venue.
		now := time.Date(2026, 11, 10, 23, 30, 0, 0, time.UTC)

		got, err := f.repo.ListUpcomingByArtist(f.ctx, a, now)

		require.NoError(t, err)
		assert.Equal(t, []string{next}, concertIDs(got))
	})

	t.Run("return today's concert at a venue where the date has not yet changed", func(t *testing.T) {
		// @spec components/entity/concert/list-upcoming-by-artist "Today's concert in another time zone"
		f := newVisibilityFixture(t, db)
		a, v := f.artist(), f.venue("US-NY", nil, nil)
		id := f.eventOn(f.discoveredSeries(), v, time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC), "", a)
		// 2026-11-10 23:30 UTC is 2026-11-10 18:30 at the venue.
		now := time.Date(2026, 11, 10, 23, 30, 0, 0, time.UTC)

		got, err := f.repo.ListUpcomingByArtist(f.ctx, a, now)

		require.NoError(t, err)
		assert.Equal(t, []string{id}, concertIDs(got))
	})

	t.Run("return the venue with its name, admin area and time zone", func(t *testing.T) {
		// @spec components/entity/concert/list-upcoming-by-artist "Venue's time zone returned"
		f := newVisibilityFixture(t, db)
		a, v := f.artist(), f.venue("TW-TPE", nil, nil)
		f.event(f.discoveredSeries(), v, 3, "", a)

		got, err := f.repo.ListUpcomingByArtist(f.ctx, a, time.Now())

		require.NoError(t, err)
		require.Len(t, got, 1)
		require.NotNil(t, got[0].Venue)
		assert.NotEmpty(t, got[0].Venue.Name)
		assert.Equal(t, new("TW-TPE"), got[0].Venue.AdminArea)
		assert.Equal(t, new("Asia/Taipei"), got[0].Venue.TimeZone)
	})

	t.Run("leave out a future DRAFT organizer concert", func(t *testing.T) {
		// @spec components/entity/concert/list-upcoming-by-artist "Draft Organizer concert excluded"
		f := newVisibilityFixture(t, db)
		a := f.artist()
		f.event(f.firstPartySeries(entity.SeriesVisibilityPublic), f.venue("JP-13", nil, nil), 3, "DRAFT", a)

		got, err := f.repo.ListUpcomingByArtist(f.ctx, a, time.Now())

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("return an empty list for an artist with only past concerts", func(t *testing.T) {
		// @spec components/entity/concert/list-upcoming-by-artist "No upcoming concerts"
		f := newVisibilityFixture(t, db)
		a := f.artist()
		f.event(f.discoveredSeries(), f.venue("JP-13", nil, nil), -3, "", a)

		got, err := f.repo.ListUpcomingByArtist(f.ctx, a, time.Now())

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("fail with INVALID_ARGUMENT when no artist is given", func(t *testing.T) {
		// @spec components/entity/concert/list-upcoming-by-artist "Missing artist"
		f := newVisibilityFixture(t, db)

		_, err := f.repo.ListUpcomingByArtist(f.ctx, "", time.Now())

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})
}

func TestConcertRepository_ListByArtists_Visibility(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	t.Run("return B's earlier concert before A's", func(t *testing.T) {
		// @spec components/entity/concert/list-by-artists "Two artists"
		f := newVisibilityFixture(t, db)
		a, b, v, s := f.artist(), f.artist(), f.venue("JP-13", nil, nil), f.discoveredSeries()
		ofA := f.event(s, v, 2, "", a)
		ofB := f.event(s, v, 1, "", b)

		got, err := f.repo.ListByArtists(f.ctx, []string{a, b})

		require.NoError(t, err)
		assert.Equal(t, []string{ofB, ofA}, concertIDs(got))
	})

	t.Run("leave out a CANCELLED organizer concert", func(t *testing.T) {
		// @spec components/entity/concert/list-by-artists "Cancelled Organizer concert excluded"
		f := newVisibilityFixture(t, db)
		a := f.artist()
		f.event(f.firstPartySeries(entity.SeriesVisibilityPublic), f.venue("JP-13", nil, nil), 3, "CANCELLED", a)

		got, err := f.repo.ListByArtists(f.ctx, []string{a})

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("return an empty list when no artist performs anywhere", func(t *testing.T) {
		// @spec components/entity/concert/list-by-artists "No concerts"
		f := newVisibilityFixture(t, db)

		got, err := f.repo.ListByArtists(f.ctx, []string{f.artist(), f.artist()})

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("return only the PUBLISHED date of a tour with a DRAFT date", func(t *testing.T) {
		// @spec components/entity/concert/list-by-artists "Draft date of a published tour excluded"
		f := newVisibilityFixture(t, db)
		a, v, s := f.artist(), f.venue("JP-13", nil, nil), f.firstPartySeries(entity.SeriesVisibilityPublic)
		pub := f.event(s, v, 3, "PUBLISHED", a)
		f.event(s, v, 4, "DRAFT", a)

		got, err := f.repo.ListByArtists(f.ctx, []string{a})

		require.NoError(t, err)
		assert.Equal(t, []string{pub}, concertIDs(got))
	})
}

func TestConcertRepository_ListByFollower_Visibility(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	t.Run("start from today when no date is given", func(t *testing.T) {
		// @spec components/entity/concert/list-by-follower "Default start is today"
		f := newVisibilityFixture(t, db)
		a, v, s := f.artist(), f.venue("JP-13", nil, nil), f.discoveredSeries()
		f.event(s, v, -1, "", a)
		tomorrow := f.event(s, v, 1, "", a)

		got, err := f.repo.ListByFollower(f.ctx, f.follower(a), nil)

		require.NoError(t, err)
		assert.Equal(t, []string{tomorrow}, concertIDs(got))
	})

	t.Run("widen the range to a past start date", func(t *testing.T) {
		// @spec components/entity/concert/list-by-follower "Past start date widens the range"
		f := newVisibilityFixture(t, db)
		a, v, s := f.artist(), f.venue("JP-13", nil, nil), f.discoveredSeries()
		f.event(s, v, -8, "", a)
		weekAgo := f.event(s, v, -7, "", a)
		tomorrow := f.event(s, v, 1, "", a)
		from := f.today.AddDate(0, 0, -7)

		got, err := f.repo.ListByFollower(f.ctx, f.follower(a), &from)

		require.NoError(t, err)
		assert.Equal(t, []string{weekAgo, tomorrow}, concertIDs(got))
	})

	t.Run("return a concert with two followed performers once", func(t *testing.T) {
		// @spec components/entity/concert/list-by-follower "Two followed performers at one concert"
		f := newVisibilityFixture(t, db)
		a, b := f.artist(), f.artist()
		id := f.event(f.discoveredSeries(), f.venue("JP-13", nil, nil), 1, "", a, b)

		got, err := f.repo.ListByFollower(f.ctx, f.follower(a, b), nil)

		require.NoError(t, err)
		assert.Equal(t, []string{id}, concertIDs(got))
	})

	t.Run("leave out a PUBLISHED event of an UNLISTED series", func(t *testing.T) {
		// @spec components/entity/concert/list-by-follower "Unlisted Organizer concert excluded"
		f := newVisibilityFixture(t, db)
		a := f.artist()
		f.event(f.firstPartySeries(entity.SeriesVisibilityUnlisted), f.venue("JP-13", nil, nil), 1, "PUBLISHED", a)

		got, err := f.repo.ListByFollower(f.ctx, f.follower(a), nil)

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("return an empty list for a user who follows nothing", func(t *testing.T) {
		// @spec components/entity/concert/list-by-follower "Follows nothing"
		f := newVisibilityFixture(t, db)
		f.event(f.discoveredSeries(), f.venue("JP-13", nil, nil), 1, "", f.artist())

		got, err := f.repo.ListByFollower(f.ctx, f.follower(), nil)

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("return only the PUBLISHED date of a tour with DRAFT and CANCELLED dates", func(t *testing.T) {
		// @spec components/entity/concert/list-by-follower "Draft and cancelled dates of a published tour excluded"
		f := newVisibilityFixture(t, db)
		a, v, s := f.artist(), f.venue("JP-13", nil, nil), f.firstPartySeries(entity.SeriesVisibilityPublic)
		pub := f.event(s, v, 1, "PUBLISHED", a)
		f.event(s, v, 2, "DRAFT", a)
		f.event(s, v, 3, "CANCELLED", a)

		got, err := f.repo.ListByFollower(f.ctx, f.follower(a), nil)

		require.NoError(t, err)
		assert.Equal(t, []string{pub}, concertIDs(got))
	})
}

func TestConcertRepository_ListByLocation_Visibility(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	// The point is Tokyo Station; Hamamatsu is about 210 km away and Shizuoka
	// about 150 km.
	tokyo := &entity.GeoLocation{AdminArea: "JP-13", Point: &entity.Coordinates{Latitude: 35.681, Longitude: 139.767}}
	shizuokaLat, shizuokaLng := 34.975, 138.383
	sapporoLat, sapporoLng := 43.062, 141.354

	t.Run("return a concert in the admin area at a venue with no coordinates", func(t *testing.T) {
		// @spec components/entity/concert/list-by-location "Same admin area without coordinates"
		f := newVisibilityFixture(t, db)
		id := f.event(f.discoveredSeries(), f.venue("JP-13", nil, nil), 2, "", f.artist())

		got, err := f.repo.ListByLocation(f.ctx, tokyo, f.today, f.today.AddDate(0, 0, 7))

		require.NoError(t, err)
		assert.Equal(t, []string{id}, concertIDs(got))
	})

	t.Run("return a concert at a venue 150 km away in the range", func(t *testing.T) {
		// @spec components/entity/concert/list-by-location "Nearby venue in range"
		f := newVisibilityFixture(t, db)
		id := f.event(f.discoveredSeries(), f.venue("JP-22", &shizuokaLat, &shizuokaLng), 2, "", f.artist())

		got, err := f.repo.ListByLocation(f.ctx, tokyo, f.today, f.today.AddDate(0, 0, 7))

		require.NoError(t, err)
		assert.Equal(t, []string{id}, concertIDs(got))
	})

	// kmEast returns the longitude km due east of lng along the parallel of
	// lat, wrapped into [-180, 180].
	kmEast := func(lat, lng, km float64) float64 {
		east := lng + km/(111.32*math.Cos(lat*math.Pi/180))
		if east > 180 {
			east -= 360
		}
		return east
	}
	for _, tc := range []struct {
		name     string
		lat, lng float64
		km       float64
	}{
		// @spec components/entity/concert/list-by-location "Nearby venue far north"
		{name: "return a concert 190 km due east at 64 degrees north", lat: 64, lng: 20, km: 190},
		// @spec components/entity/concert/list-by-location "Nearby venue across the 180° meridian"
		{name: "return a concert across the 180th meridian", lat: 0, lng: 179.5, km: 111},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newVisibilityFixture(t, db)
			venueLat, venueLng := tc.lat, kmEast(tc.lat, tc.lng, tc.km)
			// The venue's admin area differs from the point's.
			id := f.event(f.discoveredSeries(), f.venue("JP-01", &venueLat, &venueLng), 2, "", f.artist())
			point := &entity.GeoLocation{AdminArea: "JP-13", Point: &entity.Coordinates{Latitude: tc.lat, Longitude: tc.lng}}

			got, err := f.repo.ListByLocation(f.ctx, point, f.today, f.today.AddDate(0, 0, 7))

			require.NoError(t, err)
			assert.Equal(t, []string{id}, concertIDs(got))
		})
	}

	t.Run("return only the admin area's concerts when there is no point", func(t *testing.T) {
		// @spec components/entity/concert/list-by-location "No point"
		f := newVisibilityFixture(t, db)
		a, s := f.artist(), f.discoveredSeries()
		inArea := f.event(s, f.venue("JP-13", nil, nil), 2, "", a)
		// About 30 km from Tokyo Station, in Kanagawa.
		lat, lng := 35.444, 139.638
		f.event(s, f.venue("JP-14", &lat, &lng), 2, "", a)

		got, err := f.repo.ListByLocation(f.ctx, &entity.GeoLocation{AdminArea: "JP-13"}, f.today, f.today.AddDate(0, 0, 7))

		require.NoError(t, err)
		assert.Equal(t, []string{inArea}, concertIDs(got))
	})

	t.Run("leave out a nearby concert the day after the range", func(t *testing.T) {
		// @spec components/entity/concert/list-by-location "Outside the date range"
		f := newVisibilityFixture(t, db)
		f.event(f.discoveredSeries(), f.venue("JP-22", &shizuokaLat, &shizuokaLng), 8, "", f.artist())

		got, err := f.repo.ListByLocation(f.ctx, tokyo, f.today, f.today.AddDate(0, 0, 7))

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("return an empty list when nothing is near or in the admin area", func(t *testing.T) {
		// @spec components/entity/concert/list-by-location "Nothing nearby"
		f := newVisibilityFixture(t, db)
		f.event(f.discoveredSeries(), f.venue("JP-01", &sapporoLat, &sapporoLng), 2, "", f.artist())

		got, err := f.repo.ListByLocation(f.ctx, tokyo, f.today, f.today.AddDate(0, 0, 7))

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("leave out DRAFT and CANCELLED dates of a published PUBLIC tour", func(t *testing.T) {
		// @spec components/entity/concert/list-by-location "Draft and cancelled dates of a published tour excluded"
		f := newVisibilityFixture(t, db)
		a, v, s := f.artist(), f.venue("JP-13", nil, nil), f.firstPartySeries(entity.SeriesVisibilityPublic)
		pub := f.event(s, v, 1, "PUBLISHED", a)
		f.event(s, v, 2, "DRAFT", a)
		f.event(s, v, 3, "CANCELLED", a)

		got, err := f.repo.ListByLocation(f.ctx, tokyo, f.today, f.today.AddDate(0, 0, 7))

		require.NoError(t, err)
		assert.Equal(t, []string{pub}, concertIDs(got))
	})
}

func TestConcertRepository_ListCatalogByArtist(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	t.Run("return only the artist's concerts, oldest first", func(t *testing.T) {
		// @spec components/entity/concert/list-catalog-by-artist "Narrowed to one artist"
		f := newVisibilityFixture(t, db)
		a, other := f.artist(), f.artist()
		v := f.venue("JP-13", nil, nil)
		unlisted := f.event(f.firstPartySeries(entity.SeriesVisibilityUnlisted), v, 5, "PUBLISHED", a)
		cancelled := f.event(f.firstPartySeries(entity.SeriesVisibilityPublic), v, 6, "CANCELLED", a)
		f.event(f.firstPartySeries(entity.SeriesVisibilityPublic), v, 7, "PUBLISHED", other)

		got, err := f.repo.ListCatalogByArtist(f.ctx, a)

		require.NoError(t, err)
		assert.Equal(t, []string{unlisted, cancelled}, concertIDs(got))
	})

	t.Run("return an empty list for an artist without concerts", func(t *testing.T) {
		// @spec components/entity/concert/list-catalog-by-artist "Artist without concerts"
		f := newVisibilityFixture(t, db)
		f.event(f.firstPartySeries(entity.SeriesVisibilityPublic), f.venue("JP-13", nil, nil), 5, "PUBLISHED", f.artist())

		got, err := f.repo.ListCatalogByArtist(f.ctx, f.artist())

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("leave out the artist's DRAFT event", func(t *testing.T) {
		// @spec components/entity/concert/list-catalog-by-artist "Draft event excluded"
		f := newVisibilityFixture(t, db)
		a := f.artist()
		s := f.firstPartySeries(entity.SeriesVisibilityPublic)
		v := f.venue("JP-13", nil, nil)
		pub := f.event(s, v, 5, "PUBLISHED", a)
		f.event(s, v, 6, "DRAFT", a)

		got, err := f.repo.ListCatalogByArtist(f.ctx, a)

		require.NoError(t, err)
		assert.Equal(t, []string{pub}, concertIDs(got))
	})

	t.Run("fail with InvalidArgument when no artist is given", func(t *testing.T) {
		// @spec components/entity/concert/list-catalog-by-artist "No artist given"
		f := newVisibilityFixture(t, db)

		_, err := f.repo.ListCatalogByArtist(f.ctx, "")

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})
}

// TestConcertRepository_ListByLocationParity runs the location query over
// venues inside, on and just outside every edge of the box, with and without
// coordinates, in and outside the admin area, and compares what it returns
// with GeoLocation.MayBeNear.
func TestConcertRepository_ListByLocationParity(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	f := newVisibilityFixture(t, db)
	const step = 1e-6

	// Tokyo, and a point in Fiji whose box crosses ±180°.
	for _, point := range []*entity.GeoLocation{
		{AdminArea: "JP-13", Point: &entity.Coordinates{Latitude: 35.681, Longitude: 139.767}},
		{AdminArea: "FJ-C", Point: &entity.Coordinates{Latitude: -18.14, Longitude: 178.44}},
	} {
		box, ok := point.Box()
		require.True(t, ok)
		p := point.Point
		east, west := box.Lng[0][1], box.Lng[0][0]
		if len(box.Lng) == 2 {
			east = box.Lng[1][1]
		}
		coords := map[string]*entity.Coordinates{
			"none":       nil,
			"center":     {Latitude: p.Latitude, Longitude: p.Longitude},
			"north edge": {Latitude: box.LatMax, Longitude: p.Longitude},
			"past north": {Latitude: box.LatMax + step, Longitude: p.Longitude},
			"south edge": {Latitude: box.LatMin, Longitude: p.Longitude},
			"past south": {Latitude: box.LatMin - step, Longitude: p.Longitude},
			"east edge":  {Latitude: p.Latitude, Longitude: east},
			"past east":  {Latitude: p.Latitude, Longitude: east + step},
			"west edge":  {Latitude: p.Latitude, Longitude: west},
			"past west":  {Latitude: p.Latitude, Longitude: west - step},
		}
		want := map[string]bool{}
		names := map[string]string{}
		artist := f.artist()
		for name, c := range coords {
			for _, area := range []string{point.AdminArea, "JP-01"} {
				venue := &entity.Venue{AdminArea: &area, Coordinates: c}
				var lat, lng *float64
				if c != nil {
					lat, lng = &c.Latitude, &c.Longitude
				}
				id := f.event(f.discoveredSeries(), f.venue(area, lat, lng), 2, "", artist)
				want[id] = point.MayBeNear(venue)
				names[id] = name + " in " + area + " around " + point.AdminArea
			}
		}

		got, err := f.repo.ListByLocation(f.ctx, point, f.today, f.today.AddDate(0, 0, 7))
		require.NoError(t, err)

		returned := map[string]bool{}
		for _, id := range concertIDs(got) {
			returned[id] = true
		}
		for id, w := range want {
			assert.Equal(t, w, returned[id], names[id])
		}
	}
}

// TestConcertRepository_ListByLocation_Latitude checks the box at any
// latitude: a venue 190 km from the reference point is read at 60°N, at
// 35°N and across the antimeridian, and one 250 km away is not.
func TestConcertRepository_ListByLocation_Latitude(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	// destination moves km due east of (lat, lng) along the parallel.
	east := func(lat, lng, km float64) (float64, float64) {
		return lat, lng + km/(111.32*math.Cos(lat*math.Pi/180))
	}
	for _, tc := range []struct {
		name     string
		area     string
		lat, lng float64
		km       float64
		want     bool
	}{
		{name: "190 km at 60°N", area: "FI-18", lat: 60.17, lng: 24.94, km: 190, want: true},
		{name: "190 km at 35°N", area: "JP-13", lat: 35.68, lng: 139.77, km: 190, want: true},
		{name: "190 km across the antimeridian near Fiji", area: "FJ-C", lat: -18.14, lng: 179.2, km: 190, want: true},
		{name: "250 km away", area: "JP-13", lat: 35.68, lng: 139.77, km: 250, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newVisibilityFixture(t, db)
			vlat, vlng := east(tc.lat, tc.lng, tc.km)
			if vlng > 180 {
				vlng -= 360
			}
			id := f.event(f.discoveredSeries(), f.venue("JP-01", &vlat, &vlng), 2, "", f.artist())
			point := &entity.GeoLocation{AdminArea: tc.area, Point: &entity.Coordinates{Latitude: tc.lat, Longitude: tc.lng}}

			got, err := f.repo.ListByLocation(f.ctx, point, f.today, f.today.AddDate(0, 0, 7))
			require.NoError(t, err)
			assert.Equal(t, tc.want, slices.Contains(concertIDs(got), id))
		})
	}
}

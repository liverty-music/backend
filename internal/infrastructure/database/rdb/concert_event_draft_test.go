package rdb_test

import (
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// draftEvent is the whole stored state of one event a contract test reads back.
type draftEvent struct {
	series, listed, start, open          string
	draftSeries, draftStart, draftListed string
	state                                string
	performers, draftPerformers          []string
}

func (f *visibilityFixture) stored(id string) draftEvent {
	f.t.Helper()
	var e draftEvent
	require.NoError(f.t, f.db.Pool.QueryRow(f.ctx, `
		SELECT COALESCE(series_id::text, ''), COALESCE(listed_venue_name, ''),
			COALESCE(to_char(local_start_time, 'HH24:MI'), ''), COALESCE(to_char(local_open_time, 'HH24:MI'), ''),
			COALESCE(draft_series_id::text, ''), COALESCE(to_char(draft_local_start_time, 'HH24:MI'), ''), COALESCE(draft_listed_venue_name, ''),
			COALESCE(publish_state::text, ''),
			ARRAY(SELECT artist_id::text FROM concert_artists WHERE event_id = e.id ORDER BY artist_id),
			ARRAY(SELECT artist_id::text FROM event_draft_artists WHERE event_id = e.id ORDER BY artist_id)
		FROM events e WHERE id = $1`, id).Scan(
		&e.series, &e.listed, &e.start, &e.open, &e.draftSeries, &e.draftStart, &e.draftListed, &e.state,
		&e.performers, &e.draftPerformers))
	return e
}

// prepared stores an event only its Organizer knows at the venue on slotDate,
// starting at start ("" when unknown), performed by the artists.
func (f *visibilityFixture) prepared(venueID, start string, artistIDs ...string) string {
	f.t.Helper()
	id := f.store(slotEvent{series: f.firstPartySeries(entity.SeriesVisibilityPublic), venue: venueID, date: slotDate, start: start, state: "PUBLISHED", artists: artistIDs})
	turnIntoDraft(f.t, f.db, id)
	return id
}

// prepare gives a discovered event an EventDraft of a new series.
func (f *visibilityFixture) prepare(eventID, start string) string {
	f.t.Helper()
	seriesID := f.firstPartySeries(entity.SeriesVisibilityPublic)
	f.exec(`UPDATE events SET draft_series_id = $2, draft_listed_venue_name = 'Draft Hall',
		draft_local_start_time = NULLIF($3, '')::time, draft_per_account_limit = 4 WHERE id = $1`, eventID, seriesID, start)
	return seriesID
}

func concertAt(seriesID, venueID string, start *entity.TimeOfDay, artistID string) *entity.Concert {
	listed := "Listed Hall"
	return &entity.Concert{
		Event:  entity.Event{ID: entity.NewID(), SeriesID: seriesID, VenueID: venueID, ListedVenueName: &listed, LocalDate: slotDate, StartTime: start},
		Series: &entity.Series{ID: seriesID}, Artists: []*entity.Artist{{ID: artistID}},
	}
}

// TestConcertRepository_EventDrafts holds the Concert behaviors to events an
// Organizer prepares, on the schema before and after the identity constraint:
// the release runs on the former, and the latter follows it.
func TestConcertRepository_EventDrafts(t *testing.T) {
	t.Parallel()
	for name, constrained := range map[string]bool{"unique index": false, "identity constraint": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := newTestDB(t)
			if constrained {
				applyEventIdentityConstraint(t, db)
			}
			testConcertEventDrafts(t, func(t *testing.T) *visibilityFixture { return newVisibilityFixture(t, db) })
		})
	}
}

func testConcertEventDrafts(t *testing.T, fixture func(t *testing.T) *visibilityFixture) {
	at18, at19 := timeOfDayAt(18, 0), timeOfDayAt(19, 0)

	t.Run("show fans nothing of a draft", func(t *testing.T) {
		// @spec components/entity/concert "Discovered event being prepared"
		f := fixture(t)
		series, v, a := f.discoveredSeries(), f.venue("JP-13", nil, nil), f.artist()
		id := f.store(slotEvent{series: series, venue: v, date: slotDate, artists: []string{a}})
		f.prepare(id, "18:00")

		got, err := f.repo.ListByIDs(f.ctx, []string{id})

		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, series, got[0].SeriesID)
		assert.Nil(t, got[0].StartTime)
		assert.Nil(t, got[0].PublishState)
	})

	t.Run("create beside an unknown start", func(t *testing.T) {
		// @spec components/entity/concert/create "Known start beside an unknown start"
		f := fixture(t)
		v, a := f.venue("JP-13", nil, nil), f.artist()
		f.store(slotEvent{series: f.discoveredSeries(), venue: v, date: slotDate, artists: []string{a}})

		_, err := f.repo.Create(f.ctx, concertAt(f.discoveredSeries(), v, &at18, a))

		if f.flag(`SELECT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'ex_events_identity')`) {
			assert.ErrorIs(t, err, apperr.ErrUnavailable)
			assert.Equal(t, 1, f.count(`SELECT count(*) FROM events`))
		} else {
			require.NoError(t, err, "the former index cannot say that an unknown start may be any time")
		}
	})

	t.Run("create at the slot of an event only an Organizer prepares", func(t *testing.T) {
		// @spec components/entity/concert/create "Event an Organizer prepares"
		// @spec components/entity/concert/create "Prepared event found by discovery"
		f := fixture(t)
		series, v, a, b := f.discoveredSeries(), f.venue("JP-13", nil, nil), f.artist(), f.artist()
		id := f.prepared(v, "18:00", b)

		got, err := f.repo.Create(f.ctx, concertAt(series, v, &at18, a))

		require.NoError(t, err)
		assert.Equal(t, []string{id}, got)
		e := f.stored(id)
		assert.Equal(t, series, e.series)
		assert.Equal(t, "Listed Hall", e.listed)
		assert.Equal(t, "18:00", e.start)
		assert.Equal(t, []string{a}, e.performers)
		assert.Equal(t, "18:00", e.draftStart)
		assert.Equal(t, []string{b}, e.draftPerformers, "the EventDraft is unchanged")
		assert.Equal(t, 1, f.count(`SELECT count(*) FROM events`))
	})

	t.Run("create in the named event", func(t *testing.T) {
		// @spec components/entity/concert/create "Named event"
		f := fixture(t)
		series, v, a := f.discoveredSeries(), f.venue("JP-13", nil, nil), f.artist()
		id := f.prepared(v, "18:00", a)
		c := concertAt(series, v, nil, a)
		c.NamedEventID = id

		_, err := f.repo.Create(f.ctx, c)

		require.NoError(t, err)
		e := f.stored(id)
		assert.Equal(t, series, e.series)
		assert.Empty(t, e.start)
		assert.Equal(t, "18:00", e.draftStart)
		assert.Equal(t, 1, f.count(`SELECT count(*) FROM events`))
	})

	correct := func(t *testing.T) (*visibilityFixture, string, string, string) {
		f := fixture(t)
		v, w := f.venue("JP-13", nil, nil), f.venue("JP-13", nil, nil)
		id := f.store(slotEvent{series: f.discoveredSeries(), venue: v, date: slotDate, start: "17:00", artists: []string{f.artist()}})
		return f, id, v, w
	}

	t.Run("correct the start time", func(t *testing.T) {
		// @spec components/entity/concert/set-event-venue-and-times "Start time corrected"
		f, id, v, _ := correct(t)
		require.NoError(t, f.repo.SetEventVenueAndTimes(f.ctx, id, v, &at19, nil))
		assert.Equal(t, "19:00", f.stored(id).start)
	})

	t.Run("move to another hall", func(t *testing.T) {
		// @spec components/entity/concert/set-event-venue-and-times "Concert moved to another hall"
		f, id, _, w := correct(t)
		require.NoError(t, f.repo.SetEventVenueAndTimes(f.ctx, id, w, nil, nil))
		assert.Equal(t, 1, f.count(`SELECT count(*) FROM events WHERE id = $1 AND venue_id = $2`, id, w))
		assert.Equal(t, "17:00", f.stored(id).start)
	})

	t.Run("refuse to move an event being prepared", func(t *testing.T) {
		// @spec components/entity/concert/set-event-venue-and-times "Venue of an event being prepared"
		f, id, _, w := correct(t)
		f.prepare(id, "17:00")
		assert.ErrorIs(t, f.repo.SetEventVenueAndTimes(f.ctx, id, w, nil, nil), apperr.ErrFailedPrecondition)
		assert.Zero(t, f.count(`SELECT count(*) FROM events WHERE id = $1 AND venue_id = $2`, id, w))
	})

	t.Run("refuse to correct an Organizer's event", func(t *testing.T) {
		// @spec components/entity/concert/set-event-venue-and-times "Organizer's event"
		f := fixture(t)
		v := f.venue("JP-13", nil, nil)
		id := f.store(slotEvent{series: f.firstPartySeries(entity.SeriesVisibilityPublic), venue: v, date: slotDate, start: "17:00", state: "PUBLISHED", artists: []string{f.artist()}})
		assert.ErrorIs(t, f.repo.SetEventVenueAndTimes(f.ctx, id, v, &at19, nil), apperr.ErrFailedPrecondition)
		assert.Equal(t, "17:00", f.stored(id).start)
	})

	t.Run("refuse a correction into another event", func(t *testing.T) {
		// @spec components/entity/concert/set-event-venue-and-times "Another event in the way"
		f, id, _, w := correct(t)
		// At the same start time, which the former index refuses too.
		f.store(slotEvent{series: f.discoveredSeries(), venue: w, date: slotDate, start: "17:00", artists: []string{f.artist()}})
		assert.ErrorIs(t, f.repo.SetEventVenueAndTimes(f.ctx, id, w, nil, nil), apperr.ErrFailedPrecondition)
	})

	for name, find := range map[string]func(f *visibilityFixture, venueID, artistID string) ([]*entity.Concert, error){
		// @spec components/entity/concert/find-events-by-venue-and-date "Event only an Organizer prepares"
		"venue and date": func(f *visibilityFixture, venueID, _ string) ([]*entity.Concert, error) {
			return f.repo.FindEventsByVenueAndDate(f.ctx, []string{venueID}, []time.Time{slotDate})
		},
		// @spec components/entity/concert/find-events-by-artist-and-date "Event only an Organizer prepares"
		"artist and date": func(f *visibilityFixture, _, artistID string) ([]*entity.Concert, error) {
			return f.repo.FindEventsByArtistAndDate(f.ctx, artistID, []time.Time{slotDate})
		},
	} {
		t.Run("find a prepared event by "+name, func(t *testing.T) {
			f := fixture(t)
			v, a := f.venue("JP-13", nil, nil), f.artist()
			id := f.prepared(v, "18:00", a)

			got, err := find(f, v, a)

			require.NoError(t, err)
			require.Len(t, got, 1)
			assert.Equal(t, id, got[0].ID)
			assert.False(t, got[0].IsInCatalog())
			assert.Equal(t, at18, *got[0].StartTime)
			assert.True(t, got[0].StartTimeHidden)
			assert.Equal(t, []string{a}, got[0].ArtistIDs())
		})
	}

	t.Run("fill fans' start time and leave the draft", func(t *testing.T) {
		// @spec components/entity/concert/fill-event-start-times "Event being prepared"
		f := fixture(t)
		id := f.store(slotEvent{series: f.discoveredSeries(), venue: f.venue("JP-13", nil, nil), date: slotDate, artists: []string{f.artist()}})
		f.prepare(id, "18:00")

		require.NoError(t, f.repo.FillEventStartTimes(f.ctx, []string{id}, []*entity.TimeOfDay{&at18}, []*entity.TimeOfDay{nil}))

		e := f.stored(id)
		assert.Equal(t, "18:00", e.start)
		assert.Equal(t, "18:00", e.draftStart)
	})

	t.Run("delete takes a prepared event out of the catalog", func(t *testing.T) {
		// @spec components/entity/concert/delete "Discovered event being prepared"
		f := fixture(t)
		a, fan := f.artist(), f.fan()
		id := f.store(slotEvent{series: f.discoveredSeries(), venue: f.venue("JP-13", nil, nil), date: slotDate, start: "18:00", listed: "Found Hall", artists: []string{a}})
		series := f.prepare(id, "")
		f.exec(`INSERT INTO ticket_journeys (user_id, event_id, status) VALUES ($1, $2, 1)`, fan, id)
		stock := seedStockForDraft(t, f.db, id)

		require.NoError(t, f.repo.Delete(f.ctx, id))

		got, err := f.repo.ListByIDs(f.ctx, []string{id})
		require.NoError(t, err)
		assert.Empty(t, got)
		e := f.stored(id)
		assert.Equal(t, series, e.draftSeries)
		assert.Equal(t, "18:00", e.draftStart, "the EventDraft takes the start time the event had")
		assert.Empty(t, e.series+e.listed+e.start)
		assert.Empty(t, e.performers)
		assert.Zero(t, f.count(`SELECT count(*) FROM ticket_journeys WHERE event_id = $1`, id))
		assert.Equal(t, 1, f.count(`SELECT count(*) FROM ticket_stocks WHERE id = $1`, stock))
	})

	// merge stores a discovered source at 18:00 and a target at the venue.
	merge := func(t *testing.T, sourceStart string) (f *visibilityFixture, source, sourceSeries, venueID string) {
		f = fixture(t)
		venueID = f.venue("JP-13", nil, nil)
		sourceSeries = f.discoveredSeries()
		source = f.store(slotEvent{series: sourceSeries, venue: f.venue("JP-13", nil, nil), date: slotDate, start: sourceStart, listed: "Zepp Haneda", artists: []string{f.artist()}})
		return f, source, sourceSeries, venueID
	}
	sale := func(f *visibilityFixture, seriesID, eventID string) string {
		id := entity.NewID()
		f.exec(`INSERT INTO ticket_sales (id, series_id, name, method, time_zone, local_start_time, local_end_time, find_time)
			VALUES ($1, $2, 'FC先行', 2, 'Asia/Tokyo', '2026-12-01 12:00', '2026-12-05 23:59', now())`, id, seriesID)
		f.exec(`INSERT INTO ticket_sale_events (ticket_sale_id, event_id) VALUES ($1, $2)`, id, eventID)
		return id
	}

	t.Run("merge keeps the Organizer's preparation", func(t *testing.T) {
		// @spec components/entity/concert/merge "Organizer's preparation kept"
		f := fixture(t)
		v, a := f.venue("JP-13", nil, nil), f.artist()
		source := f.store(slotEvent{series: f.discoveredSeries(), venue: v, date: slotDate, start: "13:00", artists: []string{a}})
		series := f.prepare(source, "13:00")
		f.exec(`INSERT INTO event_draft_artists (event_id, artist_id) VALUES ($1, $2)`, source, a)
		target := f.store(slotEvent{series: f.discoveredSeries(), venue: v, date: slotDate, start: "18:00", artists: []string{a}})
		stock := seedStockForDraft(t, f.db, source)
		scanner := seedEventScanner(t, f.db, source)

		require.NoError(t, f.repo.Merge(f.ctx, source, target))

		e := f.stored(target)
		assert.Equal(t, series, e.draftSeries)
		assert.Equal(t, "13:00", e.draftStart)
		assert.Equal(t, []string{a}, e.draftPerformers)
		assert.Equal(t, 1, f.count(`SELECT count(*) FROM ticket_stocks WHERE id = $1 AND event_id = $2`, stock, target))
		assert.Equal(t, 1, f.count(`SELECT count(*) FROM scanners WHERE id = $1 AND event_id = $2`, string(scanner), target))
	})

	for name, sourceStart := range map[string]string{"with a start time": "18:00", "without one": ""} {
		t.Run("merge a source "+name+" into an event only its Organizer knows", func(t *testing.T) {
			// @spec components/entity/concert/merge "Target only its Organizer knows"
			// @spec components/entity/concert/merge "Target only its Organizer knows and a discovered sale"
			f, source, sourceSeries, v := merge(t, sourceStart)
			target := f.prepared(v, "19:00", f.artist())
			saleID := sale(f, sourceSeries, source)

			require.NoError(t, f.repo.Merge(f.ctx, source, target))

			e := f.stored(target)
			assert.Equal(t, sourceSeries, e.series)
			assert.Equal(t, "Zepp Haneda", e.listed)
			assert.Equal(t, sourceStart, e.start, "fans see what the source had")
			assert.Equal(t, "19:00", e.draftStart)
			assert.Equal(t, 1, f.count(`SELECT count(*) FROM ticket_sale_events WHERE ticket_sale_id = $1 AND event_id = $2`, saleID, target))
		})
	}

	publishedTarget := func(f *visibilityFixture, v, start string) string {
		return f.store(slotEvent{series: f.firstPartySeries(entity.SeriesVisibilityPublic), venue: v, date: slotDate, start: start, state: "PUBLISHED", artists: []string{f.artist()}})
	}

	t.Run("merge the last event of a selling series into a published one", func(t *testing.T) {
		// @spec components/entity/concert/merge "Last event of a discovered series with a sale into a published event"
		f, source, sourceSeries, v := merge(t, "18:00")
		target := publishedTarget(f, v, "19:00")
		saleID := sale(f, sourceSeries, source)
		fan := f.fan()
		f.exec(`INSERT INTO ticket_journeys (user_id, event_id, status, status_set_by) VALUES ($1, $2, 1, 'platform')`, fan, source)

		require.NoError(t, f.repo.Merge(f.ctx, source, target))

		assert.Equal(t, 1, f.count(`SELECT count(*) FROM ticket_sales WHERE id = $1 AND series_id = $2`, saleID, sourceSeries))
		assert.Zero(t, f.count(`SELECT count(*) FROM ticket_sale_events WHERE ticket_sale_id = $1`, saleID))
		// @spec components/entity/concert/merge "Who set the status is kept"
		assert.Equal(t, 1, f.count(`SELECT count(*) FROM ticket_journeys WHERE user_id = $1 AND event_id = $2 AND status_set_by = 'platform'`, fan, target))
	})

	t.Run("merge keeps a published target's details", func(t *testing.T) {
		// @spec components/entity/concert/merge "Published target keeps its details"
		f, source, _, v := merge(t, "18:00")
		target := publishedTarget(f, v, "")

		require.NoError(t, f.repo.Merge(f.ctx, source, target))

		assert.Empty(t, f.stored(target).start)
	})

	t.Run("merge fills a start time only the source knows", func(t *testing.T) {
		// @spec components/entity/concert/merge "Start time only the source knows"
		f, source, _, v := merge(t, "18:00")
		target := f.store(slotEvent{series: f.discoveredSeries(), venue: v, date: slotDate, artists: []string{f.artist()}})

		require.NoError(t, f.repo.Merge(f.ctx, source, target))

		assert.Equal(t, "18:00", f.stored(target).start)
	})
}

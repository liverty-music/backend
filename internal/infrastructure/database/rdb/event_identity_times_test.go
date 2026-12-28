package rdb_test

import (
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestEventIdentity_BothStartTimes holds the Concert behaviors to the two
// start times of an Event an Organizer prepares: the one fans see and the
// EventDraft's.
func TestEventIdentity_BothStartTimes(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	at13 := timeOfDayAt(13, 0)

	// shown is a discovered Event that shows 13:00 and is prepared at 18:00.
	shown := func(t *testing.T) (f *visibilityFixture, id, venueID, artistID string) {
		t.Helper()
		f = newVisibilityFixture(t, db)
		venueID, artistID = f.venue("JP-13", nil, nil), f.artist()
		id = f.store(slotEvent{series: f.discoveredSeries(), venue: venueID, date: slotDate, start: "13:00", artists: []string{artistID}})
		f.prepare(id, "18:00")
		return f, id, venueID, artistID
	}

	t.Run("refuse a second event at either time", func(t *testing.T) {
		// @spec components/entity/event "Second concert at the time fans see"
		f, _, v, _ := shown(t)
		for _, start := range []string{"13:00", "18:00"} {
			_, err := f.db.Pool.Exec(f.ctx, `INSERT INTO events (id, series_id, venue_id, local_event_date, local_start_time, listed_venue_name)
				VALUES ($1, $2, $3, $4, $5::time, 'Hall')`, entity.NewID(), f.discoveredSeries(), v, slotDate, start)
			assert.ErrorContains(t, err, "ex_events_identity", start)
		}
		assert.Equal(t, 1, f.count(`SELECT count(*) FROM events`))
	})

	t.Run("create at the time fans see", func(t *testing.T) {
		// @spec components/entity/concert/create "Time fans see beside a prepared one"
		f, id, v, _ := shown(t)
		b := f.artist()

		_, err := f.repo.Create(f.ctx, concertAt(f.discoveredSeries(), v, &at13, b))

		require.NoError(t, err)
		assert.Equal(t, 1, f.count(`SELECT count(*) FROM events`))
		assert.Contains(t, f.stored(id).performers, b)
	})

	t.Run("find returns both start times", func(t *testing.T) {
		// @spec components/entity/concert/find-events-by-venue-and-date "Both start times returned"
		f, id, v, _ := shown(t)

		got, err := f.repo.FindEventsByVenueAndDate(f.ctx, []string{v}, []time.Time{slotDate})

		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, id, got[0].ID)
		assert.Equal(t, timeOfDayAt(18, 0), *got[0].StartTime)
		require.NotNil(t, got[0].OwnStartTime)
		assert.Equal(t, at13, *got[0].OwnStartTime)
	})

	t.Run("leave a time another event has unfilled", func(t *testing.T) {
		// @spec components/entity/concert/fill-event-start-times "Time another Event has"
		f := newVisibilityFixture(t, db)
		v, a := f.venue("JP-13", nil, nil), f.artist()
		f.store(slotEvent{series: f.discoveredSeries(), venue: v, date: slotDate, start: "13:00", artists: []string{a}})
		// An Event prepared at 18:00 before discovery knew any start time of it.
		id := f.prepared(v, "18:00", a)
		f.exec(`UPDATE events SET series_id = $2, listed_venue_name = 'Hall', publish_state = NULL WHERE id = $1`, id, f.discoveredSeries())

		require.NoError(t, f.repo.FillEventStartTimes(f.ctx, []string{id}, []*entity.TimeOfDay{&at13}, []*entity.TimeOfDay{nil}))

		assert.Empty(t, f.stored(id).start)
	})

	t.Run("merge past a time a third event has", func(t *testing.T) {
		// @spec components/entity/concert/merge "Time a third Event has"
		f := newVisibilityFixture(t, db)
		v, w, a := f.venue("JP-13", nil, nil), f.venue("JP-13", nil, nil), f.artist()
		f.store(slotEvent{series: f.discoveredSeries(), venue: v, date: slotDate, start: "13:00", artists: []string{f.artist()}})
		target := f.prepared(v, "18:00", a)
		f.exec(`UPDATE events SET series_id = $2, listed_venue_name = 'Hall', publish_state = NULL WHERE id = $1`, target, f.discoveredSeries())
		source := f.store(slotEvent{series: f.discoveredSeries(), venue: w, date: slotDate, start: "13:00", artists: []string{a}})

		require.NoError(t, f.repo.Merge(f.ctx, source, target))

		assert.Empty(t, f.stored(target).start)
		assert.Zero(t, f.count(`SELECT count(*) FROM events WHERE id = $1`, source))
	})

	t.Run("merge stores the listed name once", func(t *testing.T) {
		f := newVisibilityFixture(t, db)
		v, a := f.venue("JP-13", nil, nil), f.artist()
		source := f.store(slotEvent{series: f.discoveredSeries(), venue: v, date: slotDate, start: "13:00", listed: "Zepp Haneda", artists: []string{a}})
		target := f.prepared(v, "19:00", a)

		require.NoError(t, f.repo.Merge(f.ctx, source, target))

		assert.Equal(t, "Zepp Haneda", f.stored(target).listed)
		assert.Zero(t, f.count(`SELECT cardinality(other_listed_venue_names) FROM events WHERE id = $1`, target))
	})

	t.Run("order an Organizer's dates by the start time returned", func(t *testing.T) {
		f := newVisibilityFixture(t, db)
		a := f.artist()
		// A discovered Event shown at 13:00 whose EventDraft has no start time.
		untimed := f.store(slotEvent{series: f.discoveredSeries(), venue: f.venue("JP-13", nil, nil), date: slotDate, start: "13:00", artists: []string{a}})
		series := f.prepare(untimed, "")
		timed := f.prepared(f.venue("JP-13", nil, nil), "18:00", a)
		f.exec(`UPDATE events SET draft_series_id = $2 WHERE id = $1`, timed, series)

		_, concerts, err := rdb.NewSeriesRepository(db, testAnnouncer).GetAuthored(f.ctx, series)

		require.NoError(t, err)
		require.Len(t, concerts, 2)
		assert.Equal(t, []string{timed, untimed}, []string{concerts[0].ID, concerts[1].ID})
	})

}

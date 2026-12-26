package entity_test

import (
	"errors"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEvent_CheckMergeInto(t *testing.T) {
	t.Parallel()

	dec19 := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	discovered := func(venueID string, date time.Time, start *entity.TimeOfDay) *entity.Event {
		return &entity.Event{ID: entity.NewID(), VenueID: venueID, LocalDate: date, StartTime: start}
	}
	notLast := func() (bool, error) { return false, nil }
	asked := func(called *bool, last bool) func() (bool, error) {
		return func() (bool, error) { *called = true; return last, nil }
	}

	t.Run("Same venue and date", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Same venue and date"
		source := discovered(testVenueA, dec19, nil)
		target := discovered(testVenueA, dec19, &testAt18)
		assert.NoError(t, source.CheckMergeInto(target, notLast))
	})

	t.Run("Same event", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Same event"
		e := discovered(testVenueA, dec19, nil)
		var called bool
		assert.ErrorIs(t, e.CheckMergeInto(e, asked(&called, true)), apperr.ErrInvalidArgument)
		assert.False(t, called, "the store fact is not asked for a refused merge")
	})

	t.Run("Different date", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Different date"
		source := discovered(testVenueA, dec19, nil)
		target := discovered(testVenueA, dec19.AddDate(0, 0, 1), nil)
		var called bool
		assert.ErrorIs(t, source.CheckMergeInto(target, asked(&called, false)), apperr.ErrInvalidArgument)
		assert.False(t, called)
	})

	t.Run("Different venue", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Different venue"
		source := discovered(testVenueA, dec19, nil)
		target := discovered(testVenueB, dec19, nil)
		assert.NoError(t, source.CheckMergeInto(target, notLast))
	})

	published, cancelled := entity.PublishStatePublished, entity.PublishStateCancelled
	draft := func() *entity.EventDraft { return &entity.EventDraft{SeriesID: entity.NewID()} }
	organizers := func(state entity.PublishState) *entity.Event {
		e := discovered(testVenueA, dec19, nil)
		e.PublishState = &state
		return e
	}
	preparedOnly := func() *entity.Event {
		e := discovered(testVenueA, dec19, nil)
		e.Draft, e.OutsideCatalog = draft(), true
		return e
	}

	t.Run("First-party event", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "First-party event"
		for _, state := range []entity.PublishState{published, cancelled} {
			var called bool
			err := organizers(state).CheckMergeInto(discovered(testVenueA, dec19, nil), asked(&called, false))
			assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
			assert.False(t, called, "the store fact is not asked for a refused merge")
		}
	})

	t.Run("Discovered event into a published one", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Discovered event into a published one"
		var called bool
		assert.NoError(t, discovered(testVenueA, dec19, nil).CheckMergeInto(organizers(published), asked(&called, true)))
		assert.NoError(t, discovered(testVenueA, dec19, nil).CheckMergeInto(organizers(cancelled), asked(&called, true)))
		assert.False(t, called, "a sale stays with its series")
	})

	t.Run("Last event of a series into one only its Organizer knows", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Last event of a series into one only its Organizer knows"
		var called bool
		assert.NoError(t, discovered(testVenueA, dec19, nil).CheckMergeInto(preparedOnly(), asked(&called, true)))
		assert.False(t, called)
	})

	t.Run("Only one of the two is being prepared", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Only one of the two is being prepared"
		source := discovered(testVenueA, dec19, nil)
		source.Draft = draft()
		assert.NoError(t, source.CheckMergeInto(discovered(testVenueA, dec19, &testAt18), notLast))
		assert.ErrorIs(t, source.CheckMergeInto(discovered(testVenueB, dec19, nil), notLast), apperr.ErrFailedPrecondition,
			"prepared details do not move to another venue")
		assert.ErrorIs(t, source.CheckMergeInto(organizers(published), notLast), apperr.ErrFailedPrecondition)
	})

	t.Run("Two EventDrafts", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Two EventDrafts"
		source := discovered(testVenueA, dec19, nil)
		source.Draft = draft()
		assert.ErrorIs(t, source.CheckMergeInto(preparedOnly(), notLast), apperr.ErrFailedPrecondition)
	})

	t.Run("Last event of a series with a ticket sale", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Last event of a series with a ticket sale"
		source := discovered(testVenueA, dec19, nil)
		target := discovered(testVenueA, dec19, nil)
		var called bool
		assert.ErrorIs(t, source.CheckMergeInto(target, asked(&called, true)), apperr.ErrFailedPrecondition)
		assert.True(t, called)
	})

	t.Run("an error reading the store fact is returned as it is", func(t *testing.T) {
		t.Parallel()
		source := discovered(testVenueA, dec19, nil)
		target := discovered(testVenueA, dec19, nil)
		failure := errors.New("lock failed")
		assert.ErrorIs(t, source.CheckMergeInto(target, func() (bool, error) { return false, failure }), failure)
	})
}

func TestEvent_VenueNamesAddedByMerge(t *testing.T) {
	t.Parallel()

	named := func(listed string, others ...string) *entity.Event {
		e := &entity.Event{OtherListedVenueNames: others}
		if listed != "" {
			e.ListedVenueName = &listed
		}
		return e
	}

	t.Run("Name the target lacks", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Name the target lacks"
		target := named("京セラドーム大阪")
		assert.Equal(t, []string{"Kyocera Dome Osaka"}, target.VenueNamesAddedByMerge(named("Kyocera Dome Osaka")))
		assert.Empty(t, target.OtherListedVenueNames, "the target itself is not changed")
	})

	t.Run("Name the target is already listed under", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Name the target is already listed under"
		target := named("Zepp Haneda(TOKYO)")
		assert.Empty(t, target.VenueNamesAddedByMerge(named("ZEPP HANEDA (TOKYO)")))
	})

	t.Run("One venue name twice in the source", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "One venue name twice in the source"
		target := named("京セラドーム大阪")
		source := named("Kyocera Dome Osaka", "KYOCERA DOME OSAKA")
		assert.Equal(t, []string{"Kyocera Dome Osaka"}, target.VenueNamesAddedByMerge(source))
	})

	t.Run("Source without names", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Source without names"
		target := named("京セラドーム大阪", "Osaka Dome")
		assert.Empty(t, target.VenueNamesAddedByMerge(named("")))
		assert.Equal(t, []string{"Osaka Dome"}, target.OtherListedVenueNames)
	})
}

func TestEvent_UpcomingAt(t *testing.T) {
	t.Parallel()

	at := func(zone string, y int, m time.Month, d int) *entity.Event {
		return &entity.Event{
			LocalDate: time.Date(y, m, d, 0, 0, 0, 0, time.UTC),
			Venue:     &entity.Venue{TimeZone: &zone},
		}
	}

	t.Run("Event today", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Event today"
		e := at("Asia/Tokyo", 2026, time.November, 11)
		assert.True(t, e.UpcomingAt(time.Date(2026, 11, 11, 14, 59, 0, 0, time.UTC)))
	})

	t.Run("Yesterday's event early in the morning", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Yesterday's event early in the morning"
		e := at("Asia/Tokyo", 2026, time.November, 10)
		assert.False(t, e.UpcomingAt(time.Date(2026, 11, 10, 23, 30, 0, 0, time.UTC)))
	})

	t.Run("Today's event in another time zone", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Today's event in another time zone"
		e := at("America/New_York", 2026, time.November, 10)
		require.NotNil(t, e.Venue.Location())
		assert.True(t, e.UpcomingAt(time.Date(2026, 11, 10, 23, 30, 0, 0, time.UTC)))
	})
}

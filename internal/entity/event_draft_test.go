package entity_test

import (
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	draftDate = time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
)

// discoveredAt is a discovered event at venue A on draftDate.
func discoveredAt(start *entity.TimeOfDay) *entity.Event {
	return &entity.Event{ID: entity.NewID(), SeriesID: "series-d", VenueID: testVenueA, LocalDate: draftDate, StartTime: start}
}

// preparedAt is an event only its Organizer knows at venue A on draftDate.
func preparedAt(start *entity.TimeOfDay) *entity.Event {
	return &entity.Event{
		ID: entity.NewID(), VenueID: testVenueA, LocalDate: draftDate, OutsideCatalog: true,
		Draft: &entity.EventDraft{SeriesID: "series-s", ListedVenueName: "Zepp", StartTime: start, PerAccountLimit: 4},
	}
}

func withDraft(e *entity.Event, seriesID string, start *entity.TimeOfDay) *entity.Event {
	e.Draft = &entity.EventDraft{SeriesID: seriesID, ListedVenueName: "Zepp Haneda", StartTime: start, PerAccountLimit: 2}
	return e
}

func TestEvent_InCatalog(t *testing.T) {
	t.Parallel()

	t.Run("Found by discovery only", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Found by discovery only"
		assert.True(t, discoveredAt(nil).IsInCatalog())
	})

	t.Run("Prepared before discovery finds it", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Prepared before discovery finds it"
		assert.False(t, preparedAt(&testAt18).IsInCatalog())
		assert.False(t, entity.NewAuthoredEvent("s", testVenueA, nil, draftDate, nil, nil, nil).IsInCatalog())
	})

	t.Run("Found and being prepared", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Found and being prepared"
		e := withDraft(discoveredAt(nil), "series-s", &testAt18)
		assert.True(t, e.IsInCatalog())
		assert.True(t, e.IsPubliclyVisible(&entity.Series{ID: "series-d"}))
	})

	t.Run("Draft date of a published tour is not visible", func(t *testing.T) {
		t.Parallel()
		organizer := "org"
		public := entity.SeriesVisibilityPublic
		series := &entity.Series{ID: "series-s", OrganizerID: &organizer, Visibility: &public}
		assert.False(t, preparedAt(nil).IsPubliclyVisible(series))
	})

	t.Run("Discovered event being prepared stays visible", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Discovered event being prepared stays visible"
		e := withDraft(discoveredAt(nil), "series-unlisted", nil)
		assert.True(t, e.IsPubliclyVisible(&entity.Series{ID: "series-d"}))
	})
}

func TestEvent_IdentifyingStartTime(t *testing.T) {
	t.Parallel()

	t.Run("Organizer's start time counts", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Organizer's start time counts"
		assert.Equal(t, &testAt18, withDraft(discoveredAt(nil), "s", &testAt18).IdentifyingStartTime())
	})

	t.Run("Only discovery knows the start time", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Only discovery knows the start time"
		assert.Equal(t, &testAt18, withDraft(discoveredAt(&testAt18), "s", nil).IdentifyingStartTime())
	})
}

func TestEvent_MayBeSamePerformanceAs(t *testing.T) {
	t.Parallel()

	t.Run("Matinee and evening shows are distinct", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Matinee and evening shows are distinct"
		assert.False(t, discoveredAt(&testAt13).MayBeSamePerformanceAs(discoveredAt(&testAt18)))
	})

	t.Run("Same slot under different series is one event", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Same slot under different series is one event"
		other := discoveredAt(&testAt18)
		other.SeriesID = "series-other"
		assert.True(t, discoveredAt(&testAt18).MayBeSamePerformanceAs(other))
	})

	t.Run("Two unknown start times collapse", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Two unknown start times collapse"
		assert.True(t, discoveredAt(nil).MayBeSamePerformanceAs(discoveredAt(nil)))
	})

	t.Run("Unknown start does not match a known start", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Unknown start does not match a known start"
		assert.True(t, discoveredAt(&testAt18).MayBeSamePerformanceAs(discoveredAt(nil)))
	})

	t.Run("Draft beside a discovered event", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Draft beside a discovered event"
		assert.True(t, discoveredAt(&testAt18).MayBeSamePerformanceAs(preparedAt(&testAt18)))
	})

	t.Run("Prepared event beside another show of the day", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Prepared event beside another show of the day"
		assert.False(t, discoveredAt(&testAt13).MayBeSamePerformanceAs(preparedAt(&testAt18)))
	})

	t.Run("another venue or date is another performance", func(t *testing.T) {
		t.Parallel()
		elsewhere, nextDay := discoveredAt(nil), discoveredAt(nil)
		elsewhere.VenueID = testVenueB
		nextDay.LocalDate = draftDate.AddDate(0, 0, 1)
		assert.False(t, discoveredAt(nil).MayBeSamePerformanceAs(elsewhere))
		assert.False(t, discoveredAt(nil).MayBeSamePerformanceAs(nextDay))
	})
}

func TestEvent_CheckCanPrepare(t *testing.T) {
	t.Parallel()

	t.Run("Event another Organizer prepares", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event-draft "Event another Organizer prepares"
		e := withDraft(discoveredAt(nil), "series-s", nil)
		assert.ErrorIs(t, e.CheckCanPrepare("series-other"), apperr.ErrFailedPrecondition)
		assert.NoError(t, e.CheckCanPrepare("series-s"))
	})

	t.Run("Published event", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event-draft "Published event"
		published := entity.PublishStatePublished
		e := discoveredAt(nil)
		e.PublishState = &published
		assert.ErrorIs(t, e.CheckCanPrepare("series-s"), apperr.ErrFailedPrecondition)
	})
}

func TestEvent_CheckNamedByDraft(t *testing.T) {
	t.Parallel()

	date := discoveredAt(&testAt18)
	assert.NoError(t, discoveredAt(nil).CheckNamedByDraft(date))

	nextDay, elsewhere := discoveredAt(nil), discoveredAt(nil)
	nextDay.LocalDate = draftDate.AddDate(0, 0, 1)
	elsewhere.VenueID = testVenueB
	published := entity.PublishStatePublished
	organizers := discoveredAt(nil)
	organizers.PublishState = &published
	for name, named := range map[string]*entity.Event{
		"another day":         nextDay,
		"another venue":       elsewhere,
		"already prepared":    withDraft(discoveredAt(nil), "series-other", nil),
		"organizer's own":     organizers,
		"outside the catalog": preparedAt(nil),
	} {
		assert.ErrorIs(t, named.CheckNamedByDraft(date), apperr.ErrFailedPrecondition, name)
	}
}

func TestEvent_AsPrepared(t *testing.T) {
	t.Parallel()

	t.Run("Discovered event being prepared", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Discovered event being prepared"
		e := withDraft(discoveredAt(nil), "series-s", &testAt18)
		view := e.AsPrepared()
		assert.Equal(t, "series-s", view.SeriesID)
		require.NotNil(t, view.PublishState)
		assert.Equal(t, entity.PublishStateDraft, *view.PublishState)
		assert.Equal(t, &testAt18, view.StartTime)
		assert.Equal(t, 2, view.Limit())
		assert.False(t, view.OutsideCatalog, "fans still see it as discovery found it")

		// @spec components/entity/event-draft "Organizer knows a start time fans do not"
		assert.Nil(t, e.StartTime)
		assert.Nil(t, e.PublishState)
		assert.Equal(t, "series-d", e.SeriesID)
	})
}

func TestEvent_PublishedFromDraft(t *testing.T) {
	t.Parallel()

	t.Run("Start time differs", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event-draft "Start time differs"
		later := entity.TimeOfDay{Hour: 18, Minute: 30}
		e := withDraft(discoveredAt(&testAt18), "series-s", &later)
		listed := "羽田"
		e.ListedVenueName = &listed
		next := e.PublishedFromDraft()
		assert.Equal(t, &later, next.StartTime)
		assert.Nil(t, next.Draft)
		assert.Equal(t, e.ID, next.ID)
		assert.Equal(t, "series-s", next.SeriesID)
		assert.True(t, next.HasPublishState(entity.PublishStatePublished))
		assert.Equal(t, "Zepp Haneda", *next.ListedVenueName)
		assert.Equal(t, []string{"羽田"}, next.OtherListedVenueNames, "the former listed venue name is kept")
		assert.False(t, next.OutsideCatalog)
	})

	t.Run("Organizer gave no start time", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event-draft "Organizer gave no start time"
		next := withDraft(discoveredAt(&testAt18), "series-s", nil).PublishedFromDraft()
		assert.Equal(t, &testAt18, next.StartTime)
	})
}

func TestEvent_Discarded(t *testing.T) {
	t.Parallel()

	t.Run("Discovered event no longer prepared", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event-draft "Discovered event no longer prepared"
		e := withDraft(discoveredAt(nil), "series-s", &testAt18)
		kept, removed := e.Discarded([]*entity.Event{e})
		assert.False(t, removed)
		assert.Nil(t, kept.Draft)
		assert.Nil(t, kept.StartTime)
		assert.Equal(t, e.ID, kept.ID)
	})

	t.Run("Another show prepared beside it", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event-draft "Another show prepared beside it"
		e := withDraft(discoveredAt(nil), "series-s", &testAt18)
		kept, removed := e.Discarded([]*entity.Event{e, discoveredAt(&testAt13)})
		assert.False(t, removed)
		assert.Equal(t, &testAt18, kept.StartTime)
	})

	t.Run("Event only the Organizer knew", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event-draft "Event only the Organizer knew"
		_, removed := preparedAt(&testAt18).Discarded(nil)
		assert.True(t, removed)
	})
}

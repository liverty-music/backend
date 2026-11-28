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
	testVenueA  = "019a0000-0000-7000-8000-00000000000a"
	testVenueB  = "019a0000-0000-7000-8000-00000000000b"
	testOrgID   = "019a0000-0000-7000-8000-000000000001"
	testDate    = time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	testAt13    = entity.TimeOfDay{Hour: 13}
	testAt18    = entity.TimeOfDay{Hour: 18}
	testAt17_30 = entity.TimeOfDay{Hour: 17, Minute: 30}
)

//go:fix inline

//go:fix inline

func eventAt(venueID string, start *entity.TimeOfDay, state *entity.PublishState) *entity.Event {
	return &entity.Event{
		ID:           entity.NewID(),
		VenueID:      venueID,
		LocalDate:    testDate,
		StartTime:    start,
		PublishState: state,
	}
}

func firstPartySeries(visibility entity.SeriesVisibility) *entity.Series {
	org := testOrgID
	return &entity.Series{OrganizerID: &org, Visibility: &visibility}
}

func TestEvent_PublishState(t *testing.T) {
	t.Parallel()

	t.Run("leave the publish state nil for an event of a discovered series", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Discovered event has no publish state"
		discovered := eventAt(testVenueA, nil, nil)
		assert.Nil(t, discovered.PublishState)
		assert.False(t, discovered.CanTransitionTo(entity.PublishStatePublished))
		assert.False(t, discovered.CanTransitionTo(entity.PublishStateCancelled))
	})

	t.Run("start a new authored event as DRAFT", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "New authored event is a draft"
		ev := entity.NewAuthoredEvent("series", testVenueA, nil, testDate, nil, nil, nil)
		assert.True(t, ev.HasPublishState(entity.PublishStateDraft))
		assert.NotEmpty(t, ev.ID)
	})

	t.Run("refuse to cancel a DRAFT event", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Draft is not cancellable"
		ev := eventAt(testVenueA, nil, new(entity.PublishStateDraft))
		assert.False(t, ev.CanTransitionTo(entity.PublishStateCancelled))
		assert.False(t, ev.IsCancellableAt(testDate.AddDate(0, 0, -1)))
		assert.True(t, ev.CanTransitionTo(entity.PublishStatePublished))
	})

	t.Run("refuse every transition from CANCELLED", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Cancelled stays cancelled"
		ev := eventAt(testVenueA, nil, new(entity.PublishStateCancelled))
		assert.False(t, ev.CanTransitionTo(entity.PublishStateDraft))
		assert.False(t, ev.CanTransitionTo(entity.PublishStatePublished))
	})
}

func TestEvent_IsCancellableAt(t *testing.T) {
	t.Parallel()

	tokyo, err := time.LoadLocation("Asia/Tokyo")
	require.NoError(t, err)
	// concert starts at 18:00 in Tokyo on 2026-12-05.
	concert := func(state entity.PublishState, start *entity.TimeOfDay) *entity.Event {
		return &entity.Event{
			LocalDate:    time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC),
			StartTime:    start,
			PublishState: &state,
			Venue:        &entity.Venue{TimeZone: new("Asia/Tokyo")},
		}
	}

	t.Run("cancellable the morning after the start", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Stopped midway, recorded the next morning"
		ev := concert(entity.PublishStatePublished, &testAt18)
		assert.True(t, ev.IsCancellableAt(time.Date(2026, 12, 6, 9, 0, 0, 0, tokyo)))
	})

	t.Run("not cancellable 24 hours after the start", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "24 hours after the start"
		ev := concert(entity.PublishStatePublished, &testAt18)
		assert.False(t, ev.IsCancellableAt(time.Date(2026, 12, 6, 18, 0, 0, 0, tokyo)))
		assert.True(t, ev.IsCancellableAt(time.Date(2026, 12, 6, 17, 59, 59, 0, tokyo)))
		limit, ok := ev.CancellationLimit()
		require.True(t, ok)
		fromStart, ok := entity.EventStart{LocalDate: ev.LocalDate, StartTime: ev.StartTime, TimeZone: "Asia/Tokyo"}.CancellationLimit()
		require.True(t, ok)
		assert.True(t, limit.Equal(fromStart))
	})

	t.Run("cancellable while the start time is not known", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Start time not known"
		ev := concert(entity.PublishStatePublished, nil)
		assert.True(t, ev.IsCancellableAt(time.Date(2027, 1, 1, 0, 0, 0, 0, tokyo)))
		_, ok := ev.CancellationLimit()
		assert.False(t, ok)
	})

	t.Run("a DRAFT event is not cancellable before its date", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Draft"
		ev := concert(entity.PublishStateDraft, &testAt18)
		assert.False(t, ev.IsCancellableAt(time.Date(2026, 12, 1, 0, 0, 0, 0, tokyo)))
	})
}

func TestEvent_IsPubliclyVisible(t *testing.T) {
	t.Parallel()

	public := firstPartySeries(entity.SeriesVisibilityPublic)
	unlisted := firstPartySeries(entity.SeriesVisibilityUnlisted)

	tests := []struct {
		name   string
		event  *entity.Event
		series *entity.Series
		want   bool
	}{
		{
			// @spec components/entity/event "Discovered event is visible"
			name:   "return true for an event of a discovered series",
			event:  eventAt(testVenueA, nil, nil),
			series: &entity.Series{},
			want:   true,
		},
		{
			// @spec components/entity/event "Published event of a public series is visible"
			name:   "return true for a PUBLISHED event of a PUBLIC series",
			event:  eventAt(testVenueA, nil, new(entity.PublishStatePublished)),
			series: public,
			want:   true,
		},
		{
			// @spec components/entity/event "Published event of an unlisted series is not visible"
			name:   "return false for a PUBLISHED event of an UNLISTED series",
			event:  eventAt(testVenueA, nil, new(entity.PublishStatePublished)),
			series: unlisted,
			want:   false,
		},
		{
			// @spec components/entity/event "Cancelled date is not visible"
			name:   "return false for a CANCELLED event of a PUBLIC series",
			event:  eventAt(testVenueA, nil, new(entity.PublishStateCancelled)),
			series: public,
			want:   false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.event.IsPubliclyVisible(tt.series))
		})
	}

	t.Run("show only the PUBLISHED date of a PUBLIC tour with a DRAFT date", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Draft date of a published tour is not visible"
		published := eventAt(testVenueA, nil, new(entity.PublishStatePublished))
		draft := eventAt(testVenueB, nil, new(entity.PublishStateDraft))
		assert.True(t, published.IsPubliclyVisible(public))
		assert.False(t, draft.IsPubliclyVisible(public))
	})
}

func TestEvent_CheckChange(t *testing.T) {
	t.Parallel()

	published := func() *entity.Event {
		ev := eventAt(testVenueA, new(testAt18), new(entity.PublishStatePublished))
		ev.OpenTime = new(testAt17_30)
		return ev
	}
	withChange := func(ev *entity.Event, change func(*entity.Event)) *entity.Event {
		next := *ev
		change(&next)
		return &next
	}

	t.Run("reject a new venue or date for a PUBLISHED event", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Published venue is fixed"
		ev := published()
		err := ev.CheckChange(withChange(ev, func(n *entity.Event) { n.VenueID = testVenueB }), false)
		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		err = ev.CheckChange(withChange(ev, func(n *entity.Event) { n.LocalDate = testDate.AddDate(0, 0, 1) }), false)
		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	t.Run("accept a new open time for a PUBLISHED event on sale", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Doors-open time after publish"
		ev := published()
		next := withChange(ev, func(n *entity.Event) { n.OpenTime = new(entity.TimeOfDay{Hour: 17}) })
		assert.NoError(t, ev.CheckChange(next, true))
	})

	t.Run("accept a first start time for a PUBLISHED event not on sale", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Start time announced after publish"
		ev := eventAt(testVenueA, nil, new(entity.PublishStatePublished))
		next := withChange(ev, func(n *entity.Event) { n.StartTime = new(testAt18) })
		assert.NoError(t, ev.CheckChange(next, false))
	})

	t.Run("reject a new start time for a PUBLISHED event on sale", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Start time on sale is fixed"
		ev := published()
		next := withChange(ev, func(n *entity.Event) { n.StartTime = new(testAt13) })
		assert.ErrorIs(t, ev.CheckChange(next, true), apperr.ErrFailedPrecondition)
	})

	t.Run("reject any change to a CANCELLED event", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "Cancelled event is fixed"
		ev := published()
		ev.PublishState = new(entity.PublishStateCancelled)
		next := withChange(ev, func(n *entity.Event) { n.OpenTime = nil })
		assert.ErrorIs(t, ev.CheckChange(next, false), apperr.ErrFailedPrecondition)
		assert.NoError(t, ev.CheckChange(withChange(ev, func(*entity.Event) {}), false))
	})

	t.Run("accept any change to a DRAFT event", func(t *testing.T) {
		t.Parallel()
		ev := eventAt(testVenueA, new(testAt18), new(entity.PublishStateDraft))
		next := withChange(ev, func(n *entity.Event) { n.VenueID = testVenueB; n.StartTime = nil })
		assert.NoError(t, ev.CheckChange(next, true))
	})
}

func TestEvent_PerAccountLimit(t *testing.T) {
	t.Parallel()

	t.Run("no limit given", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/event "No limit given"
		ev := entity.NewAuthoredEvent("series", testVenueA, nil, testDate, nil, nil, nil)
		assert.Equal(t, 4, ev.Limit())
		assert.NoError(t, ev.ValidatePerAccountLimit())
	})

	tests := []struct {
		name  string
		limit int
		valid bool
	}{
		{name: "limit of 1", limit: 1, valid: true},
		{name: "limit of 10", limit: 10, valid: true},
		{
			// @spec components/entity/event "Limit larger than one admission code"
			name:  "limit of 11",
			limit: 11,
		},
		{
			// @spec components/entity/event "Limit of zero"
			name:  "limit of 0",
			limit: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ev := entity.NewAuthoredEvent("series", testVenueA, nil, testDate, nil, nil, &tt.limit)
			if tt.valid {
				assert.NoError(t, ev.ValidatePerAccountLimit())
			} else {
				assert.ErrorIs(t, ev.ValidatePerAccountLimit(), apperr.ErrInvalidArgument)
			}
		})
	}
}

func TestEvent_Fits(t *testing.T) {
	t.Parallel()

	seatS, seatA := entity.SeatTypeID("seat-s"), entity.SeatTypeID("seat-a")
	ev := entity.NewAuthoredEvent("series", testVenueA, nil, testDate, nil, nil, nil)
	tests := []struct {
		name     string
		held     entity.HeldTickets
		seatType entity.SeatTypeID
		count    int
		want     bool
	}{
		{
			// @spec components/entity/event "Presale winner in a general sale"
			name:     "4 S席 held, 1 more S席",
			held:     entity.HeldTickets{Count: 4, SeatTypeID: &seatS},
			seatType: seatS,
			count:    1,
		},
		{
			// @spec components/entity/event "Topping up"
			name:     "2 S席 held, 2 more S席",
			held:     entity.HeldTickets{Count: 2, SeatTypeID: &seatS},
			seatType: seatS,
			count:    2,
			want:     true,
		},
		{
			// @spec components/entity/event "Another seat type"
			name:     "2 S席 held, 1 A席",
			held:     entity.HeldTickets{Count: 2, SeatTypeID: &seatS},
			seatType: seatA,
			count:    1,
		},
		{
			// @spec components/entity/event "First application"
			name:     "nothing held, 2 A席",
			held:     entity.HeldTickets{},
			seatType: seatA,
			count:    2,
			want:     true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, ev.Fits(tt.held, tt.seatType, tt.count))
		})
	}
}

func TestEvent_CanBeStocked(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		state   *entity.PublishState
		wantErr bool
	}{
		{"draft", new(entity.PublishStateDraft), false},
		{"published", new(entity.PublishStatePublished), false},
		{"discovered, without a publish state", nil, false},
		{"cancelled", new(entity.PublishStateCancelled), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := (&entity.Event{PublishState: tt.state}).CanBeStocked()
			if tt.wantErr {
				assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestEvent_CheckScannerAllowed(t *testing.T) {
	t.Parallel()

	start := entity.TimeOfDay{Hour: 19}
	tests := []struct {
		name    string
		state   *entity.PublishState
		start   *entity.TimeOfDay
		wantErr bool
	}{
		{"published with a start time", new(entity.PublishStatePublished), &start, false},
		{"draft", new(entity.PublishStateDraft), &start, true},
		{"cancelled", new(entity.PublishStateCancelled), &start, true},
		{"discovered, without a publish state", nil, &start, true},
		{"published without a start time", new(entity.PublishStatePublished), nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := (&entity.Event{PublishState: tt.state, StartTime: tt.start}).CheckScannerAllowed()
			if tt.wantErr {
				assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestEvent_IsInCatalog(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		state *entity.PublishState
		want  bool
	}{
		"discovered": {nil, true},
		"published":  {new(entity.PublishStatePublished), true},
		"cancelled":  {new(entity.PublishStateCancelled), true},
		"draft":      {new(entity.PublishStateDraft), false},
	} {
		assert.Equal(t, tt.want, (&entity.Event{PublishState: tt.state}).IsInCatalog(), name)
	}
}

func TestEvent_ListedUnder(t *testing.T) {
	t.Parallel()

	name := func(s string) *string { return &s }
	tests := []struct {
		name  string
		event *entity.Event
		given string
		want  bool
	}{
		{
			// @spec components/entity/event "Listed venue name"
			name:  "Listed venue name",
			event: &entity.Event{ListedVenueName: name("Zepp Haneda(TOKYO)")},
			given: "ZEPP HANEDA (TOKYO)",
			want:  true,
		},
		{
			// @spec components/entity/event "Other listed venue name"
			name:  "Other listed venue name",
			event: &entity.Event{ListedVenueName: name("京セラドーム大阪"), OtherListedVenueNames: []string{"Kyocera Dome Osaka"}},
			given: "Kyocera Dome Osaka",
			want:  true,
		},
		{
			// @spec components/entity/event "Name of another venue"
			name:  "Name of another venue",
			event: &entity.Event{ListedVenueName: name("京セラドーム大阪")},
			given: "Kyocera Dome Osaka",
			want:  false,
		},
		{
			name:  "an event with no name is listed under no name",
			event: &entity.Event{},
			given: "",
			want:  false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.event.ListedUnder(tt.given))
		})
	}
}

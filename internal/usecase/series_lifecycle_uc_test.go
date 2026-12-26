package usecase_test

import (
	"context"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const (
	lifecycleSeriesID = "019a0000-0000-7000-8000-0000000000a1"
	lifecycleVenueID  = "019a0000-0000-7000-8000-0000000000b1"
	lifecyclePlaceID  = "ChIJ-zepp-haneda"
	lifecycleVenue    = "Zepp Haneda"
	lifecycleArtist2  = "019a0000-0000-7000-8000-0000000000c2"
)

// lifecycleSeries returns a first-party Series of the authoring organizer with
// the given visibility.
func lifecycleSeries(visibility entity.SeriesVisibility) *entity.Series {
	return &entity.Series{
		ID:          lifecycleSeriesID,
		Title:       "ARENA TOUR 2026",
		Type:        entity.SeriesTypeTour,
		OrganizerID: new(authoringOrgID),
		Visibility:  &visibility,
	}
}

// lifecycleEvent returns a stored Event of the series in the given state,
// at Zepp Haneda on date, as GetAuthored returns it.
func lifecycleEvent(id string, state entity.PublishState, date time.Time, start *entity.TimeOfDay) *entity.Event {
	return &entity.Event{
		ID:              id,
		SeriesID:        lifecycleSeriesID,
		VenueID:         lifecycleVenueID,
		Venue:           &entity.Venue{ID: lifecycleVenueID, Name: "Zepp Haneda (TOKYO)", GooglePlaceID: new(lifecyclePlaceID), TimeZone: new("Asia/Tokyo")},
		ListedVenueName: new(lifecycleVenue),
		LocalDate:       date,
		StartTime:       start,
		PublishState:    &state,
		PerAccountLimit: new(4),
	}
}

// inputFor returns the input that resends a stored event unchanged.
func inputFor(e *entity.Event) *usecase.DraftEventInput {
	return &usecase.DraftEventInput{
		EventID:         new(e.ID),
		VenueName:       *e.ListedVenueName,
		PlaceID:         e.Venue.GooglePlaceID,
		LocalDate:       e.LocalDate,
		StartTime:       e.StartTime,
		OpenTime:        e.OpenTime,
		PerAccountLimit: e.PerAccountLimit,
	}
}

// editOf returns the edit of the stored series as the editor sends it back.
func editOf(s *entity.Series) *entity.Series {
	v := *s.Visibility
	return &entity.Series{Title: s.Title, Type: s.Type, SourceURL: s.SourceURL, Visibility: &v}
}

// at returns the wall-clock time of day hour:00 at the Venue.
func at(_ time.Time, hour int) *entity.TimeOfDay { return todAt(hour, 0) }

func representsArtists(d *authoringDeps, ids ...string) {
	artists := make([]*entity.Artist, len(ids))
	for i, id := range ids {
		artists[i] = &entity.Artist{ID: id}
	}
	d.organizerRepo.EXPECT().ListArtists(mock.Anything, authoringOrgID).Return(artists, nil).Maybe()
}

func TestSeriesUseCase_Create_Lifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("store one DRAFT event for a represented artist and announce nothing", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/create "Draft for a represented artist"
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)
		d.venueRepo.EXPECT().GetByPlaceID(mock.Anything, lifecyclePlaceID).Return(&entity.Venue{ID: lifecycleVenueID}, nil).Once()
		var stored []*entity.Event
		d.seriesRepo.EXPECT().CreateDraft(mock.Anything, mock.Anything, mock.Anything, []string{authoringArtistID}).
			Run(func(_ context.Context, s *entity.Series, events []*entity.Event, _ []string) {
				assert.Equal(t, authoringOrgID, *s.OrganizerID)
				stored = events
			}).Return(nil).Once()
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, mock.Anything).Return(lifecycleSeries(entity.SeriesVisibilityPublic), nil, nil).Once()

		_, _, err := d.uc.Create(ctx, authoringOrgID, editOf(lifecycleSeries(entity.SeriesVisibilityPublic)),
			[]*usecase.DraftEventInput{{VenueName: lifecycleVenue, PlaceID: new(lifecyclePlaceID), LocalDate: futureDate()}},
			[]string{authoringArtistID})

		require.NoError(t, err)
		require.Len(t, stored, 1)
		assert.True(t, stored[0].HasPublishState(entity.PublishStateDraft))
	})

	t.Run("store two DRAFT events for two showtimes on one date", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/create "Two showtimes"
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)
		d.venueRepo.EXPECT().GetByPlaceID(mock.Anything, lifecyclePlaceID).Return(&entity.Venue{ID: lifecycleVenueID}, nil).Twice()
		var stored []*entity.Event
		d.seriesRepo.EXPECT().CreateDraft(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			Run(func(_ context.Context, _ *entity.Series, events []*entity.Event, _ []string) { stored = events }).
			Return(nil).Once()
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, mock.Anything).Return(lifecycleSeries(entity.SeriesVisibilityPublic), nil, nil).Once()

		date := futureDate()
		_, _, err := d.uc.Create(ctx, authoringOrgID, editOf(lifecycleSeries(entity.SeriesVisibilityPublic)), []*usecase.DraftEventInput{
			{VenueName: lifecycleVenue, PlaceID: new(lifecyclePlaceID), LocalDate: date, StartTime: at(date, 13)},
			{VenueName: lifecycleVenue, PlaceID: new(lifecyclePlaceID), LocalDate: date, StartTime: at(date, 18)},
		}, []string{authoringArtistID})

		require.NoError(t, err)
		require.Len(t, stored, 2)
		for _, e := range stored {
			assert.True(t, e.HasPublishState(entity.PublishStateDraft))
		}
		assert.NotEqual(t, stored[0].ID, stored[1].ID)
	})

	invalid := []struct {
		name   string
		inputs []*usecase.DraftEventInput
		// holdsVenue makes a Venue hold the place id: the date is refused at
		// the Venue's own time zone, after the Venue is found.
		holdsVenue bool
	}{
		{
			// @spec components/usecase/series/create "No event"
			name: "fail with INVALID_ARGUMENT when no event is given",
		},
		{
			// @spec components/usecase/series/create "Date in the past"
			name:       "fail with INVALID_ARGUMENT for a date before today at the Venue",
			inputs:     []*usecase.DraftEventInput{{VenueName: lifecycleVenue, PlaceID: new(lifecyclePlaceID), LocalDate: authoringNow.AddDate(0, 0, -1).Truncate(24 * time.Hour)}},
			holdsVenue: true,
		},
		{
			// @spec components/usecase/series/create "Doors after start"
			name: "fail with INVALID_ARGUMENT when doors open after the start",
			inputs: []*usecase.DraftEventInput{{
				VenueName: lifecycleVenue, PlaceID: new(lifecyclePlaceID), LocalDate: futureDate(),
				StartTime: at(futureDate(), 18), OpenTime: at(futureDate(), 19),
			}},
		},
	}
	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := newAuthoringDeps(t)
			representsArtists(d, authoringArtistID)
			if tt.holdsVenue {
				d.venueRepo.EXPECT().GetByPlaceID(mock.Anything, lifecyclePlaceID).Return(&entity.Venue{ID: lifecycleVenueID, TimeZone: new("Asia/Tokyo")}, nil).Once()
			}

			_, _, err := d.uc.Create(ctx, authoringOrgID, editOf(lifecycleSeries(entity.SeriesVisibilityPublic)), tt.inputs, []string{authoringArtistID})

			assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		})
	}

	t.Run("accept today's date at a Venue behind UTC", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/create "Today at a venue behind UTC"
		// authoringNow is 2026-10-12 03:00 UTC, 2026-10-11 20:00 in Los Angeles.
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)
		d.venueRepo.EXPECT().GetByPlaceID(mock.Anything, lifecyclePlaceID).Return(&entity.Venue{ID: lifecycleVenueID, TimeZone: new("America/Los_Angeles")}, nil).Once()
		d.seriesRepo.EXPECT().CreateDraft(mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Once()
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, mock.Anything).Return(lifecycleSeries(entity.SeriesVisibilityPublic), nil, nil).Once()
		dayAtVenue := time.Date(2026, 10, 11, 0, 0, 0, 0, time.UTC)

		_, _, err := d.uc.Create(ctx, authoringOrgID, editOf(lifecycleSeries(entity.SeriesVisibilityPublic)),
			[]*usecase.DraftEventInput{{VenueName: lifecycleVenue, PlaceID: new(lifecyclePlaceID), LocalDate: dayAtVenue}},
			[]string{authoringArtistID})

		require.NoError(t, err)
	})

	t.Run("store the times of a show abroad as given at its Venue", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/create "Show abroad"
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)
		d.venueRepo.EXPECT().GetByPlaceID(mock.Anything, lifecyclePlaceID).Return(&entity.Venue{ID: lifecycleVenueID, TimeZone: new("Asia/Seoul")}, nil).Once()
		var stored []*entity.Event
		d.seriesRepo.EXPECT().CreateDraft(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			Run(func(_ context.Context, _ *entity.Series, events []*entity.Event, _ []string) { stored = events }).Return(nil).Once()
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, mock.Anything).Return(lifecycleSeries(entity.SeriesVisibilityPublic), nil, nil).Once()

		_, _, err := d.uc.Create(ctx, authoringOrgID, editOf(lifecycleSeries(entity.SeriesVisibilityPublic)),
			[]*usecase.DraftEventInput{{VenueName: lifecycleVenue, PlaceID: new(lifecyclePlaceID), LocalDate: futureDate(), StartTime: todAt(18, 30)}},
			[]string{authoringArtistID})

		require.NoError(t, err)
		require.Len(t, stored, 1)
		assert.Equal(t, todAt(18, 30), stored[0].StartTime)
		assert.True(t, stored[0].HasPublishState(entity.PublishStateDraft))
	})

	t.Run("fail with INVALID_ARGUMENT for a time the clocks skip at the Venue", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/create "Time skipped by daylight saving"
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)
		d.venueRepo.EXPECT().GetByPlaceID(mock.Anything, lifecyclePlaceID).Return(&entity.Venue{ID: lifecycleVenueID, TimeZone: new("America/New_York")}, nil).Once()
		// No CreateDraft expectation: nothing is stored.

		_, _, err := d.uc.Create(ctx, authoringOrgID, editOf(lifecycleSeries(entity.SeriesVisibilityPublic)),
			[]*usecase.DraftEventInput{{VenueName: lifecycleVenue, PlaceID: new(lifecyclePlaceID),
				LocalDate: time.Date(2027, 3, 14, 0, 0, 0, 0, time.UTC), StartTime: todAt(2, 30)}},
			[]string{authoringArtistID})

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	t.Run("store no new Venue when a later event of the save is refused", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/create "Time skipped by daylight saving"
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)
		d.venueRepo.EXPECT().GetByPlaceID(mock.Anything, lifecyclePlaceID).Return(nil, apperr.New(codes.NotFound, "no venue")).Twice()
		d.mapCatalog.EXPECT().GetPlace(mock.Anything, lifecyclePlaceID).Return(&entity.MapPlace{}, nil).Once()
		// No Venue Create and no CreateDraft expectation: nothing is stored.
		newPlace := func(date time.Time, start *entity.TimeOfDay) *usecase.DraftEventInput {
			return &usecase.DraftEventInput{
				VenueName: lifecycleVenue, PlaceID: new(lifecyclePlaceID), AdminArea: new("US-NY"),
				TimeZone: new("America/New_York"), LocalDate: date, StartTime: start,
			}
		}

		_, _, err := d.uc.Create(ctx, authoringOrgID, editOf(lifecycleSeries(entity.SeriesVisibilityPublic)), []*usecase.DraftEventInput{
			newPlace(time.Date(2027, 3, 13, 0, 0, 0, 0, time.UTC), todAt(2, 30)),
			newPlace(time.Date(2027, 3, 14, 0, 0, 0, 0, time.UTC), todAt(2, 30)),
		}, []string{authoringArtistID})

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	t.Run("check the event again at a Venue another writer stored first", func(t *testing.T) {
		t.Parallel()
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)
		d.venueRepo.EXPECT().GetByPlaceID(mock.Anything, lifecyclePlaceID).Return(nil, apperr.New(codes.NotFound, "no venue")).Twice()
		d.mapCatalog.EXPECT().GetPlace(mock.Anything, lifecyclePlaceID).Return(&entity.MapPlace{}, nil).Once()
		// The surviving Venue is in Asia/Tokyo, where the date has passed
		// although it has not in the member's zone.
		d.venueRepo.EXPECT().Create(mock.Anything, mock.Anything).Return(lifecycleVenueID, nil).Once()
		// No CreateDraft expectation: nothing is stored.

		at := func(date time.Time) *usecase.DraftEventInput {
			return &usecase.DraftEventInput{
				VenueName: lifecycleVenue, PlaceID: new(lifecyclePlaceID), AdminArea: new("US-CA"),
				TimeZone: new("America/Los_Angeles"), LocalDate: date,
			}
		}

		// The first event is fine at the surviving Venue; the second, of the
		// same place, is not.
		_, _, err := d.uc.Create(ctx, authoringOrgID, editOf(lifecycleSeries(entity.SeriesVisibilityPublic)), []*usecase.DraftEventInput{
			at(futureDate()), at(time.Date(2026, 10, 11, 0, 0, 0, 0, time.UTC)),
		}, []string{authoringArtistID})

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	t.Run("fail with PERMISSION_DENIED for an artist the organizer does not represent", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/create "Unrepresented artist"
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)

		_, _, err := d.uc.Create(ctx, authoringOrgID, editOf(lifecycleSeries(entity.SeriesVisibilityPublic)),
			[]*usecase.DraftEventInput{{VenueName: lifecycleVenue, PlaceID: new(lifecyclePlaceID), LocalDate: futureDate()}},
			[]string{lifecycleArtist2})

		assert.ErrorIs(t, err, apperr.ErrPermissionDenied)
	})
}

func TestSeriesUseCase_Update_Lifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	date := futureDate()
	const (
		pubID   = "019a0000-0000-7000-8000-0000000000e1"
		draftID = "019a0000-0000-7000-8000-0000000000e2"
	)

	t.Run("fail with PERMISSION_DENIED for a series of another organizer", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/update "Another Organizer's series"
		d := newAuthoringDeps(t)
		other := lifecycleSeries(entity.SeriesVisibilityPublic)
		other.OrganizerID = new("019a0000-0000-7000-8000-0000000000ff")
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(other, nil, nil).Once()

		_, _, err := d.uc.Update(ctx, authoringOrgID, lifecycleSeriesID, editOf(other), nil, []string{authoringArtistID})

		assert.ErrorIs(t, err, apperr.ErrPermissionDenied)
	})

	t.Run("fail with PERMISSION_DENIED for an unknown series", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/update "Unknown series"
		d := newAuthoringDeps(t)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(nil, nil, apperr.New(codes.NotFound, "no series")).Once()

		_, _, err := d.uc.Update(ctx, authoringOrgID, lifecycleSeriesID, editOf(lifecycleSeries(entity.SeriesVisibilityPublic)), nil, nil)

		assert.ErrorIs(t, err, apperr.ErrPermissionDenied)
	})

	t.Run("fail with INVALID_ARGUMENT when doors open after the start", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/update "Doors after start"
		d := newAuthoringDeps(t)
		s := lifecycleSeries(entity.SeriesVisibilityPublic)
		draft := lifecycleEvent(draftID, entity.PublishStateDraft, date, nil)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, concertsOf([]*entity.Event{draft}, nil), nil).Once()
		representsArtists(d, authoringArtistID)
		inp := inputFor(draft)
		inp.StartTime, inp.OpenTime = at(date, 18), at(date, 19)

		_, _, err := d.uc.Update(ctx, authoringOrgID, lifecycleSeriesID, editOf(s), []*usecase.DraftEventInput{inp}, []string{authoringArtistID})

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	t.Run("fail with INVALID_ARGUMENT when a PUBLISHED date is corrected to a skipped time", func(t *testing.T) {
		t.Parallel()
		d := newAuthoringDeps(t)
		s := lifecycleSeries(entity.SeriesVisibilityPublic)
		springForward := time.Date(2027, time.March, 14, 0, 0, 0, 0, time.UTC)
		pub := lifecycleEvent(pubID, entity.PublishStatePublished, springForward, nil)
		pub.Venue.TimeZone = new("America/New_York")
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, concertsOf([]*entity.Event{pub}, nil), nil).Once()
		representsArtists(d, authoringArtistID)
		inp := inputFor(pub)
		inp.OpenTime = &entity.TimeOfDay{Hour: 2, Minute: 30}

		_, _, err := d.uc.Update(ctx, authoringOrgID, lifecycleSeriesID, editOf(s), []*usecase.DraftEventInput{inp}, []string{authoringArtistID})

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	t.Run("accept a past PUBLISHED date given unchanged with a new open time", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/update "Correcting a past published date"
		d := newAuthoringDeps(t)
		s := lifecycleSeries(entity.SeriesVisibilityPublic)
		yesterday := authoringNow.AddDate(0, 0, -1).Truncate(24 * time.Hour)
		pub := lifecycleEvent(pubID, entity.PublishStatePublished, yesterday, at(yesterday, 18))
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, concertsOf([]*entity.Event{pub}, nil), nil).Times(3)
		representsArtists(d, authoringArtistID)
		d.seriesRepo.EXPECT().Update(mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Once()
		inp := inputFor(pub)
		inp.OpenTime = at(yesterday, 17)

		_, _, err := d.uc.Update(ctx, authoringOrgID, lifecycleSeriesID, editOf(s), []*usecase.DraftEventInput{inp}, []string{authoringArtistID})

		require.NoError(t, err)
	})

	refused := []struct {
		name  string
		setup func(d *authoringDeps) (*entity.Series, []*usecase.DraftEventInput)
	}{
		{
			// @spec components/usecase/series/update "Published per-account limit changed"
			name: "a PUBLISHED event given with another per-account limit",
			setup: func(d *authoringDeps) (*entity.Series, []*usecase.DraftEventInput) {
				s := lifecycleSeries(entity.SeriesVisibilityPublic)
				pub := lifecycleEvent(pubID, entity.PublishStatePublished, date, nil)
				d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, concertsOf([]*entity.Event{pub}, nil), nil).Once()
				inp := inputFor(pub)
				inp.PerAccountLimit = new(2)
				return editOf(s), []*usecase.DraftEventInput{inp}
			},
		},
		{
			// @spec components/usecase/series/update "Published venue changed"
			name: "a PUBLISHED event given at another venue",
			setup: func(d *authoringDeps) (*entity.Series, []*usecase.DraftEventInput) {
				s := lifecycleSeries(entity.SeriesVisibilityPublic)
				pub := lifecycleEvent(pubID, entity.PublishStatePublished, date, nil)
				d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, concertsOf([]*entity.Event{pub}, nil), nil).Once()
				inp := inputFor(pub)
				inp.VenueName, inp.PlaceID = "Budokan", new("ChIJ-budokan")
				return editOf(s), []*usecase.DraftEventInput{inp}
			},
		},
		{
			// A published date keeps its date as well as its venue.
			name: "a PUBLISHED event given with another date",
			setup: func(d *authoringDeps) (*entity.Series, []*usecase.DraftEventInput) {
				s := lifecycleSeries(entity.SeriesVisibilityPublic)
				pub := lifecycleEvent(pubID, entity.PublishStatePublished, date, nil)
				d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, concertsOf([]*entity.Event{pub}, nil), nil).Once()
				inp := inputFor(pub)
				inp.LocalDate = date.AddDate(0, 0, 7)
				return editOf(s), []*usecase.DraftEventInput{inp}
			},
		},
		{
			// @spec components/usecase/series/update "Published date left out"
			name: "a PUBLISHED event left out",
			setup: func(d *authoringDeps) (*entity.Series, []*usecase.DraftEventInput) {
				s := lifecycleSeries(entity.SeriesVisibilityPublic)
				pub := lifecycleEvent(pubID, entity.PublishStatePublished, date, nil)
				draft := lifecycleEvent(draftID, entity.PublishStateDraft, date.AddDate(0, 0, 1), nil)
				d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, concertsOf([]*entity.Event{pub, draft}, nil), nil).Once()
				return editOf(s), []*usecase.DraftEventInput{inputFor(draft)}
			},
		},
		{
			// @spec components/usecase/series/update "Visibility changed after publish"
			name: "visibility changed from PUBLIC to UNLISTED with a PUBLISHED event",
			setup: func(d *authoringDeps) (*entity.Series, []*usecase.DraftEventInput) {
				s := lifecycleSeries(entity.SeriesVisibilityPublic)
				pub := lifecycleEvent(pubID, entity.PublishStatePublished, date, nil)
				d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, concertsOf([]*entity.Event{pub}, nil), nil).Once()
				return editOf(lifecycleSeries(entity.SeriesVisibilityUnlisted)), []*usecase.DraftEventInput{inputFor(pub)}
			},
		},
		{
			// @spec components/usecase/series/update "Start time on sale"
			name: "a PUBLISHED event's start time changed while a TicketSale offers it",
			setup: func(d *authoringDeps) (*entity.Series, []*usecase.DraftEventInput) {
				s := lifecycleSeries(entity.SeriesVisibilityPublic)
				pub := lifecycleEvent(pubID, entity.PublishStatePublished, date, at(date, 18))
				d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, concertsOf([]*entity.Event{pub}, nil), nil).Once()
				d.ticketSales.EXPECT().ListByEvent(mock.Anything, pubID).Return([]*entity.TicketSale{{}}, nil).Once()
				inp := inputFor(pub)
				inp.StartTime = at(date, 19)
				return editOf(s), []*usecase.DraftEventInput{inp}
			},
		},
	}
	for _, tt := range refused {
		t.Run("fail with FAILED_PRECONDITION and change nothing for "+tt.name, func(t *testing.T) {
			t.Parallel()
			d := newAuthoringDeps(t)
			representsArtists(d, authoringArtistID)
			edit, inputs := tt.setup(d)

			_, _, err := d.uc.Update(ctx, authoringOrgID, lifecycleSeriesID, edit, inputs, []string{authoringArtistID})

			assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
			d.seriesRepo.AssertNotCalled(t, "Update", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
			d.venueRepo.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
		})
	}

	// updated runs a successful Update and returns the events passed to
	// Series.Update.
	updated := func(t *testing.T, d *authoringDeps, s *entity.Series, stored []*entity.Event, inputs []*usecase.DraftEventInput) []*entity.Event {
		t.Helper()
		var given []*entity.Event
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, concertsOf(stored, nil), nil).Times(3)
		d.seriesRepo.EXPECT().Update(mock.Anything, mock.Anything, mock.Anything, []string{authoringArtistID}).
			Run(func(_ context.Context, _ *entity.Series, events []*entity.Event, _ []string) { given = events }).
			Return(nil).Once()

		_, _, err := d.uc.Update(ctx, authoringOrgID, lifecycleSeriesID, editOf(s), inputs, []string{authoringArtistID})

		require.NoError(t, err)
		return given
	}

	t.Run("correct a PUBLISHED event whose Venue has no place id", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/update "Published date without a place id"
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)
		pub := lifecycleEvent(pubID, entity.PublishStatePublished, date, nil)
		pub.Venue = &entity.Venue{ID: lifecycleVenueID, Name: "Zepp Haneda (TOKYO)"}
		inp := inputFor(pub)
		inp.PlaceID = nil
		edit := lifecycleSeries(entity.SeriesVisibilityPublic)
		s := lifecycleSeries(entity.SeriesVisibilityPublic)
		edit.Title = "XX Tour 2026 (追加公演あり)"

		var given []*entity.Event
		var series *entity.Series
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, concertsOf([]*entity.Event{pub}, nil), nil).Times(3)
		d.seriesRepo.EXPECT().Update(mock.Anything, mock.Anything, mock.Anything, []string{authoringArtistID}).
			Run(func(_ context.Context, sr *entity.Series, events []*entity.Event, _ []string) {
				series, given = sr, events
			}).
			Return(nil).Once()

		_, _, err := d.uc.Update(ctx, authoringOrgID, lifecycleSeriesID, editOf(edit), []*usecase.DraftEventInput{inp}, []string{authoringArtistID})

		require.NoError(t, err)
		assert.Equal(t, "XX Tour 2026 (追加公演あり)", series.Title)
		require.Len(t, given, 1)
		assert.Equal(t, lifecycleVenueID, given[0].VenueID)
	})

	t.Run("merge the discovered event a PUBLISHED date names when its start time changes", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/update "Member confirms the discovered concert"
		const discovered = "019a0000-0000-7000-8000-0000000000e9"
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)
		pub := lifecycleEvent(pubID, entity.PublishStatePublished, date, nil)
		s := lifecycleSeries(entity.SeriesVisibilityPublic)
		inp := inputFor(pub)
		inp.StartTime, inp.DiscoveredEventID = at(date, 18), new(discovered)

		var given []*entity.Event
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, concertsOf([]*entity.Event{pub}, nil), nil)
		d.ticketSales.EXPECT().ListByEvent(mock.Anything, pubID).Return(nil, nil)
		d.seriesRepo.EXPECT().Update(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			Run(func(_ context.Context, _ *entity.Series, events []*entity.Event, _ []string) { given = events }).
			Return(nil).Once()

		_, _, err := d.uc.Update(ctx, authoringOrgID, lifecycleSeriesID, editOf(s), []*usecase.DraftEventInput{inp}, []string{authoringArtistID})

		require.NoError(t, err)
		require.Len(t, given, 1)
		assert.Equal(t, discovered, given[0].NamedEventID)
	})

	t.Run("refuse a new date without a place id", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/update "New date without a place id"
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)
		s := lifecycleSeries(entity.SeriesVisibilityPublic)
		pub := lifecycleEvent(pubID, entity.PublishStatePublished, date, nil)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, concertsOf([]*entity.Event{pub}, nil), nil).Once()
		added := &usecase.DraftEventInput{VenueName: "Zepp Osaka Bayside", LocalDate: futureDate()}

		_, _, err := d.uc.Update(ctx, authoringOrgID, lifecycleSeriesID, editOf(s), []*usecase.DraftEventInput{inputFor(pub), added}, []string{authoringArtistID})

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		d.seriesRepo.AssertNotCalled(t, "Update", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("set the start time of a PUBLISHED event no TicketSale offers", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/update "Start time before any sale"
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)
		pub := lifecycleEvent(pubID, entity.PublishStatePublished, date, nil)
		d.ticketSales.EXPECT().ListByEvent(mock.Anything, pubID).Return(nil, nil).Twice()
		inp := inputFor(pub)
		inp.StartTime = at(date, 18)

		given := updated(t, d, lifecycleSeries(entity.SeriesVisibilityPublic), []*entity.Event{pub}, []*usecase.DraftEventInput{inp})

		require.Len(t, given, 1)
		assert.Equal(t, pubID, given[0].ID)
		assert.Equal(t, at(date, 18), given[0].StartTime)
		assert.Equal(t, lifecycleVenueID, given[0].VenueID)
	})

	t.Run("a discovered sale naming a PUBLISHED event is not a TicketSale offering it", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/update "Start time before any sale"
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)
		pub := lifecycleEvent(pubID, entity.PublishStatePublished, date, nil)
		found := time.Date(2026, 10, 1, 21, 0, 0, 0, time.UTC)
		discovered := &entity.TicketSale{FindTime: &found}
		d.ticketSales.EXPECT().ListByEvent(mock.Anything, pubID).Return([]*entity.TicketSale{discovered}, nil).Twice()
		inp := inputFor(pub)
		inp.StartTime = at(date, 18)

		given := updated(t, d, lifecycleSeries(entity.SeriesVisibilityPublic), []*entity.Event{pub}, []*usecase.DraftEventInput{inp})

		require.Len(t, given, 1)
		assert.Equal(t, at(date, 18), given[0].StartTime)
	})

	t.Run("pass only the DRAFT event given, so the one left out is removed", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/update "Event removed"
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)
		d.venueRepo.EXPECT().GetByPlaceID(mock.Anything, lifecyclePlaceID).Return(&entity.Venue{ID: lifecycleVenueID}, nil).Once()
		kept := lifecycleEvent(draftID, entity.PublishStateDraft, date, nil)
		dropped := lifecycleEvent("019a0000-0000-7000-8000-0000000000e3", entity.PublishStateDraft, date.AddDate(0, 0, 1), nil)

		given := updated(t, d, lifecycleSeries(entity.SeriesVisibilityPublic), []*entity.Event{kept, dropped}, []*usecase.DraftEventInput{inputFor(kept)})

		require.Len(t, given, 1)
		assert.Equal(t, draftID, given[0].ID)
	})

	t.Run("correct the title and a PUBLISHED event's doors-open time without announcing", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/update "Published concert corrected"
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)
		s := lifecycleSeries(entity.SeriesVisibilityPublic)
		pub := lifecycleEvent(pubID, entity.PublishStatePublished, date, at(date, 18))
		inp := inputFor(pub)
		inp.OpenTime = at(date, 17)
		var edit *entity.Series
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, concertsOf([]*entity.Event{pub}, nil), nil).Times(3)
		d.seriesRepo.EXPECT().Update(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			Run(func(_ context.Context, series *entity.Series, events []*entity.Event, _ []string) {
				edit = series
				require.Len(t, events, 1)
				assert.Equal(t, at(date, 17), events[0].OpenTime)
				assert.True(t, events[0].HasPublishState(entity.PublishStatePublished))
			}).Return(nil).Once()
		next := editOf(s)
		next.Title = "ARENA TOUR 2026 FINAL"

		_, _, err := d.uc.Update(ctx, authoringOrgID, lifecycleSeriesID, next, []*usecase.DraftEventInput{inp}, []string{authoringArtistID})

		require.NoError(t, err)
		assert.Equal(t, "ARENA TOUR 2026 FINAL", edit.Title)
	})

	t.Run("add an event without an id to a published series as a new date", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/update "Additional date added as a draft"
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)
		d.venueRepo.EXPECT().GetByPlaceID(mock.Anything, lifecyclePlaceID).Return(&entity.Venue{ID: lifecycleVenueID}, nil).Once()
		pub := lifecycleEvent(pubID, entity.PublishStatePublished, date, nil)
		added := &usecase.DraftEventInput{VenueName: lifecycleVenue, PlaceID: new(lifecyclePlaceID), LocalDate: date.AddDate(0, 0, 7)}

		given := updated(t, d, lifecycleSeries(entity.SeriesVisibilityPublic), []*entity.Event{pub}, []*usecase.DraftEventInput{inputFor(pub), added})

		require.Len(t, given, 2)
		assert.Empty(t, given[1].ID, "a new date has no id until Series.Update stores it")
		assert.True(t, given[1].HasPublishState(entity.PublishStateDraft))
	})
}

func TestSeriesUseCase_Publish_Lifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	date := futureDate()
	const (
		draftA = "019a0000-0000-7000-8000-0000000000e1"
		draftB = "019a0000-0000-7000-8000-0000000000e2"
		pubC   = "019a0000-0000-7000-8000-0000000000e3"
	)
	artists := []*entity.Artist{{ID: authoringArtistID}}

	// published expects the second GetAuthored and the analytics report of a
	// successful publish.
	published := func(d *authoringDeps, s *entity.Series, after []*entity.Event, performers []*entity.Artist) {
		if after == nil {
			after = []*entity.Event{lifecycleEvent(draftA, entity.PublishStatePublished, date, nil)}
		}
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, concertsOf(after, performers), nil).Once()
	}

	t.Run("fail with PERMISSION_DENIED for a series of another organizer", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/publish "Another Organizer's series"
		d := newAuthoringDeps(t)
		other := lifecycleSeries(entity.SeriesVisibilityPublic)
		other.OrganizerID = new("019a0000-0000-7000-8000-0000000000ff")
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(other, nil, nil).Once()

		_, _, err := d.uc.Publish(ctx, authoringOrgID, lifecycleSeriesID, nil)

		assert.ErrorIs(t, err, apperr.ErrPermissionDenied)
	})

	t.Run("fail with FAILED_PRECONDITION and publish nothing without a performer", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/publish "No performer"
		d := newAuthoringDeps(t)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).
			Return(lifecycleSeries(entity.SeriesVisibilityPublic), concertsOf([]*entity.Event{lifecycleEvent(draftA, entity.PublishStateDraft, date, nil)}, nil), nil).Once()

		_, _, err := d.uc.Publish(ctx, authoringOrgID, lifecycleSeriesID, nil)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		d.seriesRepo.AssertNotCalled(t, "PublishEvents", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("publish a draft with no description or cover image", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/publish "No cover image"
		d := newAuthoringDeps(t)
		s := lifecycleSeries(entity.SeriesVisibilityPublic)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).
			Return(s, concertsOf([]*entity.Event{lifecycleEvent(draftA, entity.PublishStateDraft, date, nil)}, artists), nil).Once()
		d.seriesRepo.EXPECT().PublishEvents(mock.Anything, lifecycleSeriesID, []string{draftA}, (*string)(nil)).Return([]string{draftA}, nil).Once()
		published(d, s, nil, artists)

		_, _, err := d.uc.Publish(ctx, authoringOrgID, lifecycleSeriesID, nil)

		require.NoError(t, err)
	})

	t.Run("return the published series with its event and performers", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/publish "Published series returned"
		d := newAuthoringDeps(t)
		s := lifecycleSeries(entity.SeriesVisibilityPublic)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).
			Return(s, concertsOf([]*entity.Event{lifecycleEvent(draftA, entity.PublishStateDraft, date, nil)}, artists), nil).Once()
		d.seriesRepo.EXPECT().PublishEvents(mock.Anything, lifecycleSeriesID, []string{draftA}, (*string)(nil)).Return([]string{draftA}, nil).Once()
		published(d, s, nil, artists)

		gotSeries, gotConcerts, err := d.uc.Publish(ctx, authoringOrgID, lifecycleSeriesID, nil)

		require.NoError(t, err)
		assert.Equal(t, s.ID, gotSeries.ID)
		require.Len(t, gotConcerts, 1)
		assert.True(t, gotConcerts[0].HasPublishState(entity.PublishStatePublished))
		assert.Equal(t, artists, gotConcerts[0].Artists)
	})

	for _, visibility := range []entity.SeriesVisibility{entity.SeriesVisibilityPublic, entity.SeriesVisibilityUnlisted} {
		t.Run("fail with FAILED_PRECONDITION when another series of the organizer holds the slot of a "+string(visibility)+" draft", func(t *testing.T) {
			t.Parallel()
			// @spec components/usecase/series/publish "Own other concert holds the slot"
			d := newAuthoringDeps(t)
			d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).
				Return(lifecycleSeries(visibility), concertsOf([]*entity.Event{lifecycleEvent(draftA, entity.PublishStateDraft, date, nil)}, artists), nil).Once()
			d.seriesRepo.EXPECT().PublishEvents(mock.Anything, lifecycleSeriesID, []string{draftA}, mock.Anything).
				Return(nil, apperr.New(codes.FailedPrecondition, "the event's slot is held by another series' event")).Once()

			_, _, err := d.uc.Publish(ctx, authoringOrgID, lifecycleSeriesID, nil)

			assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		})
	}

	t.Run("fail with FAILED_PRECONDITION when the series has no DRAFT event", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/publish "Already published"
		d := newAuthoringDeps(t)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).
			Return(lifecycleSeries(entity.SeriesVisibilityPublic), concertsOf([]*entity.Event{lifecycleEvent(pubC, entity.PublishStatePublished, date, nil)}, artists), nil).Once()

		_, _, err := d.uc.Publish(ctx, authoringOrgID, lifecycleSeriesID, nil)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	t.Run("publish the one DRAFT date of a published tour and announce only it", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/publish "Additional date on a published tour"
		d := newAuthoringDeps(t)
		s := lifecycleSeries(entity.SeriesVisibilityPublic)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, concertsOf([]*entity.Event{
			lifecycleEvent(pubC, entity.PublishStatePublished, date, nil),
			lifecycleEvent(draftA, entity.PublishStateDraft, date.AddDate(0, 0, 1), nil),
		}, artists), nil).Once()
		d.seriesRepo.EXPECT().PublishEvents(mock.Anything, lifecycleSeriesID, []string{draftA}, (*string)(nil)).Return([]string{draftA}, nil).Once()
		published(d, s, nil, artists)

		_, _, err := d.uc.Publish(ctx, authoringOrgID, lifecycleSeriesID, nil)

		require.NoError(t, err)
	})

	t.Run("publish only the named date of two drafts", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/publish "Only the named date"
		d := newAuthoringDeps(t)
		s := lifecycleSeries(entity.SeriesVisibilityPublic)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, concertsOf([]*entity.Event{
			lifecycleEvent(draftA, entity.PublishStateDraft, date, nil),
			lifecycleEvent(draftB, entity.PublishStateDraft, date.AddDate(0, 0, 1), nil),
		}, artists), nil).Once()
		d.seriesRepo.EXPECT().PublishEvents(mock.Anything, lifecycleSeriesID, []string{draftB}, (*string)(nil)).Return([]string{draftB}, nil).Once()
		published(d, s, nil, artists)

		_, _, err := d.uc.Publish(ctx, authoringOrgID, lifecycleSeriesID, []string{draftB})

		require.NoError(t, err)
	})

	// aNewToken matches the share token Publish generates: given, and not
	// empty.
	aNewToken := mock.MatchedBy(func(token *string) bool { return token != nil && *token != "" })

	t.Run("give an UNLISTED draft a share token with the publish, announce nothing and still report the publish", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/publish "Unlisted publish"
		d := newAuthoringDeps(t)
		s := lifecycleSeries(entity.SeriesVisibilityUnlisted)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).
			Return(s, concertsOf([]*entity.Event{lifecycleEvent(draftA, entity.PublishStateDraft, date, nil)}, artists), nil).Once()
		// The token is stored by Series.PublishEvents; Series.SetUnlistedToken
		// is not expected, so a call to it fails the test.
		d.seriesRepo.EXPECT().PublishEvents(mock.Anything, lifecycleSeriesID, []string{draftA}, aNewToken).Return([]string{draftA}, nil).Once()
		published(d, s, nil, artists)

		_, concerts, err := d.uc.Publish(ctx, authoringOrgID, lifecycleSeriesID, nil)

		require.NoError(t, err)
		require.Len(t, concerts, 1)
		assert.True(t, concerts[0].HasPublishState(entity.PublishStatePublished))
	})

	t.Run("give no new token when a new date of an UNLISTED series that has one is published", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/publish "New date keeps the share link"
		d := newAuthoringDeps(t)
		s := lifecycleSeries(entity.SeriesVisibilityUnlisted)
		s.UnlistedToken = new("existing-token")
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, concertsOf([]*entity.Event{
			lifecycleEvent(pubC, entity.PublishStatePublished, date, nil),
			lifecycleEvent(draftA, entity.PublishStateDraft, date.AddDate(0, 0, 1), nil),
		}, artists), nil).Once()
		d.seriesRepo.EXPECT().PublishEvents(mock.Anything, lifecycleSeriesID, []string{draftA}, (*string)(nil)).Return([]string{draftA}, nil).Once()
		published(d, s, nil, artists)

		got, _, err := d.uc.Publish(ctx, authoringOrgID, lifecycleSeriesID, nil)

		require.NoError(t, err)
		require.NotNil(t, got.UnlistedToken)
		assert.Equal(t, "existing-token", *got.UnlistedToken)
	})

	t.Run("fail and write nothing else when Series.PublishEvents fails for an UNLISTED draft", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/publish "Failed publish leaves no token"
		d := newAuthoringDeps(t)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).
			Return(lifecycleSeries(entity.SeriesVisibilityUnlisted), concertsOf([]*entity.Event{lifecycleEvent(draftA, entity.PublishStateDraft, date, nil)}, artists), nil).Once()
		// Series.PublishEvents stores the token and the publish together or
		// neither, and it is the only write Publish makes: the mock fails the
		// test on any other call, Series.SetUnlistedToken included.
		d.seriesRepo.EXPECT().PublishEvents(mock.Anything, lifecycleSeriesID, []string{draftA}, aNewToken).
			Return(nil, apperr.New(codes.Unavailable, "the announcement could not be recorded")).Once()

		_, _, err := d.uc.Publish(ctx, authoringOrgID, lifecycleSeriesID, nil)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("give the token again when an UNLISTED draft is published after a failed publish", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/publish "Repeated publish after a failure"
		d := newAuthoringDeps(t)
		s := lifecycleSeries(entity.SeriesVisibilityUnlisted)
		draft := concertsOf([]*entity.Event{lifecycleEvent(draftA, entity.PublishStateDraft, date, nil)}, artists)
		// The failed publish stored nothing, so the second Publish reads the
		// same token-less draft and passes a token again.
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, draft, nil).Twice()
		d.seriesRepo.EXPECT().PublishEvents(mock.Anything, lifecycleSeriesID, []string{draftA}, aNewToken).
			Return(nil, apperr.New(codes.Unavailable, "the announcement could not be recorded")).Once()
		_, _, err := d.uc.Publish(ctx, authoringOrgID, lifecycleSeriesID, nil)
		require.ErrorIs(t, err, apperr.ErrUnavailable)

		d.seriesRepo.EXPECT().PublishEvents(mock.Anything, lifecycleSeriesID, []string{draftA}, aNewToken).Return([]string{draftA}, nil).Once()
		withToken := *s
		withToken.UnlistedToken = new("stored-token")
		published(d, &withToken, nil, artists)

		got, concerts, err := d.uc.Publish(ctx, authoringOrgID, lifecycleSeriesID, nil)

		require.NoError(t, err)
		require.NotNil(t, got.UnlistedToken)
		require.Len(t, concerts, 1)
		assert.True(t, concerts[0].HasPublishState(entity.PublishStatePublished))
	})
}

func TestSeriesUseCase_Cancel_Lifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	date := futureDate()
	ids := []string{
		"019a0000-0000-7000-8000-0000000000e1",
		"019a0000-0000-7000-8000-0000000000e2",
		"019a0000-0000-7000-8000-0000000000e3",
	}
	eventsIn := func(state entity.PublishState, n int) []*entity.Event {
		events := make([]*entity.Event, n)
		for i := range n {
			events[i] = lifecycleEvent(ids[i], state, date.AddDate(0, 0, i), nil)
		}
		return events
	}

	t.Run("fail with PERMISSION_DENIED for an unknown series", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/cancel "Unknown series"
		d := newAuthoringDeps(t)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(nil, nil, apperr.New(codes.NotFound, "no series")).Once()

		err := d.uc.Cancel(ctx, authoringOrgID, lifecycleSeriesID, nil)

		assert.ErrorIs(t, err, apperr.ErrPermissionDenied)
	})

	t.Run("cancel every PUBLISHED event of a tour and announce them together", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/cancel "Cancel a published concert"
		d := newAuthoringDeps(t)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).
			Return(lifecycleSeries(entity.SeriesVisibilityPublic), concertsOf(eventsIn(entity.PublishStatePublished, 3), nil), nil).Once()
		d.seriesRepo.EXPECT().CancelEvents(mock.Anything, lifecycleSeriesID, ids, authoringNow).Return(ids, nil).Once()

		require.NoError(t, d.uc.Cancel(ctx, authoringOrgID, lifecycleSeriesID, nil))
	})

	t.Run("discard an all-DRAFT series and announce nothing", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/cancel "Cancel a draft"
		d := newAuthoringDeps(t)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).
			Return(lifecycleSeries(entity.SeriesVisibilityPublic), concertsOf(eventsIn(entity.PublishStateDraft, 2), nil), nil).Once()
		d.seriesRepo.EXPECT().CancelEvents(mock.Anything, lifecycleSeriesID, ids[:2], authoringNow).Return(nil, nil).Once()

		require.NoError(t, d.uc.Cancel(ctx, authoringOrgID, lifecycleSeriesID, nil))
	})

	t.Run("fail with FAILED_PRECONDITION when every event is already CANCELLED", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/cancel "Cancel twice"
		d := newAuthoringDeps(t)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).
			Return(lifecycleSeries(entity.SeriesVisibilityPublic), concertsOf(eventsIn(entity.PublishStateCancelled, 2), nil), nil).Once()

		err := d.uc.Cancel(ctx, authoringOrgID, lifecycleSeriesID, nil)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		d.seriesRepo.AssertNotCalled(t, "CancelEvents", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	})

	// A tour with one date that started 30 hours before authoringNow (12:00
	// in Tokyo on 2026-10-12) and two in the future.
	tourWithHeldDate := func() []*entity.Event {
		start := &entity.TimeOfDay{Hour: 6}
		return []*entity.Event{
			lifecycleEvent(ids[0], entity.PublishStatePublished, time.Date(2026, 10, 11, 0, 0, 0, 0, time.UTC), start),
			lifecycleEvent(ids[1], entity.PublishStatePublished, date, start),
			lifecycleEvent(ids[2], entity.PublishStatePublished, date.AddDate(0, 0, 1), start),
		}
	}

	t.Run("leave out the held date when no date is named", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/cancel "Rest of a tour"
		d := newAuthoringDeps(t)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).
			Return(lifecycleSeries(entity.SeriesVisibilityPublic), concertsOf(tourWithHeldDate(), nil), nil).Once()
		d.seriesRepo.EXPECT().CancelEvents(mock.Anything, lifecycleSeriesID, ids[1:], authoringNow).Return(ids[1:], nil).Once()

		require.NoError(t, d.uc.Cancel(ctx, authoringOrgID, lifecycleSeriesID, nil))
	})

	t.Run("pass a named held date on and return its refusal", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/cancel "Held concert named"
		d := newAuthoringDeps(t)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).
			Return(lifecycleSeries(entity.SeriesVisibilityPublic), concertsOf(tourWithHeldDate(), nil), nil).Once()
		d.seriesRepo.EXPECT().CancelEvents(mock.Anything, lifecycleSeriesID, ids[:1], authoringNow).
			Return(nil, apperr.New(codes.FailedPrecondition, "past its cancellation limit")).Once()

		err := d.uc.Cancel(ctx, authoringOrgID, lifecycleSeriesID, ids[:1])

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	t.Run("cancel only the named date of three", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/cancel "Cancel one date"
		d := newAuthoringDeps(t)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).
			Return(lifecycleSeries(entity.SeriesVisibilityPublic), concertsOf(eventsIn(entity.PublishStatePublished, 3), nil), nil).Once()
		d.seriesRepo.EXPECT().CancelEvents(mock.Anything, lifecycleSeriesID, []string{ids[1]}, authoringNow).Return([]string{ids[1]}, nil).Once()

		require.NoError(t, d.uc.Cancel(ctx, authoringOrgID, lifecycleSeriesID, []string{ids[1]}))
	})
}

func TestSeriesUseCase_Create_PerAccountLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// created stores a draft with one event given the limit and returns the
	// stored events.
	created := func(t *testing.T, limit *int) ([]*entity.Event, error) {
		t.Helper()
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)
		var stored []*entity.Event
		if limit == nil || (*limit >= 1 && *limit <= 10) {
			d.venueRepo.EXPECT().GetByPlaceID(mock.Anything, lifecyclePlaceID).Return(&entity.Venue{ID: lifecycleVenueID}, nil).Once()
			d.seriesRepo.EXPECT().CreateDraft(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
				Run(func(_ context.Context, _ *entity.Series, events []*entity.Event, _ []string) { stored = events }).
				Return(nil).Once()
			d.seriesRepo.EXPECT().GetAuthored(mock.Anything, mock.Anything).Return(lifecycleSeries(entity.SeriesVisibilityPublic), nil, nil).Once()
		}
		_, _, err := d.uc.Create(ctx, authoringOrgID, editOf(lifecycleSeries(entity.SeriesVisibilityPublic)),
			[]*usecase.DraftEventInput{{VenueName: lifecycleVenue, PlaceID: new(lifecyclePlaceID), LocalDate: futureDate(), PerAccountLimit: limit}},
			[]string{authoringArtistID})
		if limit != nil && (*limit < 1 || *limit > 10) {
			d.seriesRepo.AssertNotCalled(t, "CreateDraft", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
			d.venueRepo.AssertNotCalled(t, "GetByPlaceID", mock.Anything, mock.Anything)
		}
		return stored, err
	}

	t.Run("no limit given", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/create "No limit given"
		stored, err := created(t, nil)

		require.NoError(t, err)
		require.Len(t, stored, 1)
		assert.Equal(t, 4, stored[0].Limit())
	})

	t.Run("limit of 2", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/create "Limit of 2"
		stored, err := created(t, new(2))

		require.NoError(t, err)
		require.Len(t, stored, 1)
		assert.Equal(t, 2, stored[0].Limit())
	})

	t.Run("limit above one admission code", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/create "Limit above one admission code"
		_, err := created(t, new(11))

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})
}

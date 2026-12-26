package usecase_test

import (
	"context"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestSeriesUseCase_DatesNamingADiscoveredEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const discovered = "019a0000-0000-7000-8000-0000000000e9"
	date := futureDate()
	named := func() []*usecase.DraftEventInput {
		return []*usecase.DraftEventInput{{
			VenueName: lifecycleVenue, PlaceID: new(lifecyclePlaceID), LocalDate: date,
			StartTime: at(date, 18), DiscoveredEventID: new(discovered),
		}}
	}
	refusal := apperr.New(codes.FailedPrecondition, "another event is in the way of the date")

	// create runs Create against a Series.CreateDraft answering with result.
	create := func(t *testing.T, result error) (stored []*entity.Event, err error) {
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)
		d.venueRepo.EXPECT().GetByPlaceID(mock.Anything, lifecyclePlaceID).Return(&entity.Venue{ID: lifecycleVenueID}, nil).Once()
		d.seriesRepo.EXPECT().CreateDraft(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			Run(func(_ context.Context, _ *entity.Series, events []*entity.Event, _ []string) { stored = events }).
			Return(result).Once()
		if result == nil {
			d.seriesRepo.EXPECT().GetAuthored(mock.Anything, mock.Anything).Return(lifecycleSeries(entity.SeriesVisibilityPublic), nil, nil).Once()
		}
		_, _, err = d.uc.Create(ctx, authoringOrgID, editOf(lifecycleSeries(entity.SeriesVisibilityPublic)), named(), []string{authoringArtistID})
		return stored, err
	}

	// update runs Update of a series with no dates yet, adding one.
	update := func(t *testing.T, result error) (stored []*entity.Event, err error) {
		d := newAuthoringDeps(t)
		representsArtists(d, authoringArtistID)
		s := lifecycleSeries(entity.SeriesVisibilityPublic)
		d.seriesRepo.EXPECT().GetAuthored(mock.Anything, lifecycleSeriesID).Return(s, nil, nil)
		d.venueRepo.EXPECT().GetByPlaceID(mock.Anything, lifecyclePlaceID).Return(&entity.Venue{ID: lifecycleVenueID}, nil).Once()
		d.seriesRepo.EXPECT().Update(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			Run(func(_ context.Context, _ *entity.Series, events []*entity.Event, _ []string) { stored = events }).
			Return(result).Once()
		_, _, err = d.uc.Update(ctx, authoringOrgID, lifecycleSeriesID, editOf(s), named(), []string{authoringArtistID})
		return stored, err
	}

	for name, save := range map[string]func(*testing.T, error) ([]*entity.Event, error){
		// @spec components/usecase/series/create "Member confirms the discovered concert"
		// @spec components/usecase/series/update "Member confirms the discovered concert"
		"create": create,
		"update": update,
	} {
		t.Run(name+" passes the confirmed concert on", func(t *testing.T) {
			t.Parallel()
			stored, err := save(t, nil)

			require.NoError(t, err)
			require.Len(t, stored, 1)
			assert.Equal(t, discovered, stored[0].NamedEventID)
		})

		// @spec components/usecase/series/create "Unanswered discovered concert"
		// @spec components/usecase/series/update "Unanswered discovered concert"
		t.Run(name+" returns the refusal for an event in the way", func(t *testing.T) {
			t.Parallel()
			_, err := save(t, refusal)

			assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		})
	}
}

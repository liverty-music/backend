package usecase_test

import (
	"context"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConcertUseCase_ListPublished(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	date := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	public := eventPageSeries(entity.SeriesVisibilityPublic, entity.PublishStatePublished)
	unlisted := eventPageSeries(entity.SeriesVisibilityUnlisted, entity.PublishStatePublished)
	// A discovered Series has no Organizer, visibility or publish state.
	discovered := &entity.Series{ID: eventPageSeriesID, Title: "Found Tour", Type: entity.SeriesTypeTour}
	cancelledState := entity.PublishStateCancelled

	published := eventPageConcert("published", date, nil, public)
	cancelled := eventPageConcertIn("cancelled", date, nil, public, &cancelledState)

	tests := []struct {
		name    string
		catalog []*entity.Concert
		want    []*entity.Concert
	}{
		{
			// @spec components/usecase/concert/list-published "Mixed catalog"
			name: "return only the published PUBLIC concert of a mixed catalog",
			catalog: []*entity.Concert{
				published,
				eventPageConcert("unlisted", date, nil, unlisted),
				eventPageConcert("discovered", date, nil, discovered),
			},
			want: []*entity.Concert{published},
		},
		{
			name:    "keep a cancelled concert of a PUBLIC series, whose page stays",
			catalog: []*entity.Concert{published, cancelled},
			want:    []*entity.Concert{published, cancelled},
		},
		{
			// @spec components/usecase/concert/list-published "Empty catalog"
			name: "return an empty list when no concert has a public page",
			catalog: []*entity.Concert{
				eventPageConcert("unlisted", date, nil, unlisted),
				eventPageConcert("discovered", date, nil, discovered),
			},
			want: []*entity.Concert{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := newConcertTestDeps(t)
			d.concertRepo.EXPECT().List(ctx).Return(tt.catalog, nil).Once()

			got, err := d.uc.ListPublished(ctx)

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("return the error of Concert.List unchanged", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		listErr := apperr.New(codes.Internal, "failed to list all concerts")
		d.concertRepo.EXPECT().List(ctx).Return(nil, listErr).Once()

		got, err := d.uc.ListPublished(ctx)

		assert.Same(t, listErr, err)
		assert.Nil(t, got)
	})
}

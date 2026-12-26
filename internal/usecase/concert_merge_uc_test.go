package usecase_test

import (
	"context"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

var mergeDay = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

// discoveredAt is a discovered Concert of the artists on mergeDay.
func discoveredAt(id, venueID string, start *entity.TimeOfDay, artistIDs ...string) *entity.Concert {
	c := &entity.Concert{Event: entity.Event{ID: id, SeriesID: "series-" + id, VenueID: venueID, LocalDate: mergeDay, StartTime: start}}
	for _, a := range artistIDs {
		c.Artists = append(c.Artists, &entity.Artist{ID: a})
	}
	return c
}

func concertIDs(concerts []*entity.Concert) []string {
	ids := make([]string, len(concerts))
	for i, c := range concerts {
		ids[i] = c.ID
	}
	return ids
}

func TestConcertUseCase_ListByPlace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	at13 := &entity.TimeOfDay{Hour: 13}
	at18 := &entity.TimeOfDay{Hour: 18}
	published := entity.PublishStatePublished

	t.Run("return the discovered concerts nobody prepares, earliest first", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert/list-by-place "Concert without a start time"
		d := newConcertTestDeps(t)
		prepared := discoveredAt("prepared", "v1", at18, "a1")
		prepared.Draft = &entity.EventDraft{SeriesID: "s"}
		organizers := discoveredAt("organizers", "v1", at18, "a1")
		organizers.PublishState = &published
		d.venueRepo.EXPECT().GetByPlaceID(ctx, "place").Return(&entity.Venue{ID: "v1"}, nil).Once()
		d.concertRepo.EXPECT().FindEventsByVenueAndDate(ctx, []string{"v1"}, []time.Time{mergeDay}).
			Return([]*entity.Concert{discoveredAt("unknown", "v1", nil), prepared, organizers, discoveredAt("evening", "v1", at18)}, nil).Once()
		d.concertRepo.EXPECT().ListByIDs(ctx, []string{"unknown", "evening"}).
			Return([]*entity.Concert{discoveredAt("unknown", "v1", nil), discoveredAt("evening", "v1", at13)}, nil).Once()

		got, err := d.uc.ListByPlace(ctx, "place", mergeDay)

		require.NoError(t, err)
		assert.Equal(t, []string{"evening", "unknown"}, concertIDs(got))
	})

	t.Run("return nothing when the only concert is being prepared", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert/list-by-place "Concert another Organizer prepares"
		d := newConcertTestDeps(t)
		prepared := discoveredAt("prepared", "v1", at18, "a1")
		prepared.Draft = &entity.EventDraft{SeriesID: "s"}
		d.venueRepo.EXPECT().GetByPlaceID(ctx, "place").Return(&entity.Venue{ID: "v1"}, nil).Once()
		d.concertRepo.EXPECT().FindEventsByVenueAndDate(ctx, mock.Anything, mock.Anything).Return([]*entity.Concert{prepared}, nil).Once()

		got, err := d.uc.ListByPlace(ctx, "place", mergeDay)

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("return nothing for a place no venue holds", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert/list-by-place "Place no Venue holds"
		d := newConcertTestDeps(t)
		d.venueRepo.EXPECT().GetByPlaceID(ctx, "place").Return(nil, apperr.New(codes.NotFound, "no venue")).Once()

		got, err := d.uc.ListByPlace(ctx, "place", mergeDay)

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("fail with INVALID_ARGUMENT without a date", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert/list-by-place "Date missing"
		d := newConcertTestDeps(t)

		_, err := d.uc.ListByPlace(ctx, "place", time.Time{})

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})
}

func TestConcertUseCase_ListMergeTargets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	self := discoveredAt("self", "v1", nil, "a1")
	sameVenue := discoveredAt("same-venue", "v1", &entity.TimeOfDay{Hour: 18}, "a2")
	sameArtist := discoveredAt("same-artist", "v2", &entity.TimeOfDay{Hour: 13}, "a1")

	tests := []struct {
		name            string
		venue, byArtist []*entity.Concert
		want            []string
	}{
		{
			// @spec components/usecase/concert/list-merge-targets "Another Artist at the same venue"
			name:  "return another artist's concert at the venue",
			venue: []*entity.Concert{self, sameVenue}, byArtist: []*entity.Concert{self},
			want: []string{"same-venue"},
		},
		{
			// @spec components/usecase/concert/list-merge-targets "Same Artist at another venue"
			name:  "return the artist's concert at another venue",
			venue: []*entity.Concert{self}, byArtist: []*entity.Concert{self, sameArtist},
			want: []string{"same-artist"},
		},
		{
			// @spec components/usecase/concert/list-merge-targets "Nothing alike"
			name:  "return nothing when no concert is alike",
			venue: []*entity.Concert{self}, byArtist: []*entity.Concert{self},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := newConcertTestDeps(t)
			d.concertRepo.EXPECT().ListByIDs(ctx, []string{"self"}).Return([]*entity.Concert{self}, nil).Once()
			d.concertRepo.EXPECT().FindEventsByVenueAndDate(ctx, []string{"v1"}, []time.Time{mergeDay}).Return(tt.venue, nil).Once()
			d.concertRepo.EXPECT().FindEventsByArtistAndDate(ctx, "a1", []time.Time{mergeDay}).Return(tt.byArtist, nil).Once()
			if len(tt.want) > 0 {
				d.concertRepo.EXPECT().ListByIDs(ctx, tt.want).
					Return([]*entity.Concert{discoveredAt(tt.want[0], "v1", nil)}, nil).Once()
			}

			got, err := d.uc.ListMergeTargets(ctx, "self")

			require.NoError(t, err)
			assert.ElementsMatch(t, tt.want, concertIDs(got))
		})
	}

	t.Run("fail with NOT_FOUND for an id no concert has", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert/list-merge-targets "Unknown concert"
		d := newConcertTestDeps(t)
		d.concertRepo.EXPECT().ListByIDs(ctx, []string{"gone"}).Return(nil, nil).Once()

		_, err := d.uc.ListMergeTargets(ctx, "gone")

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func TestConcertUseCase_Merge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("merge the concert to remove into the one to keep", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert/merge "One concert found for two Artists"
		d := newConcertTestDeps(t)
		d.concertRepo.EXPECT().Merge(ctx, "source", "target").Return(nil).Once()

		require.NoError(t, d.uc.Merge(ctx, "source", "target"))
	})

	t.Run("fail with INVALID_ARGUMENT without the concert to keep", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert/merge "Missing id"
		d := newConcertTestDeps(t)

		assert.ErrorIs(t, d.uc.Merge(ctx, "source", ""), apperr.ErrInvalidArgument)
	})

	t.Run("return the refusal of Concert.Merge", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert/merge "Merge refused"
		d := newConcertTestDeps(t)
		d.concertRepo.EXPECT().Merge(ctx, "source", "target").Return(apperr.New(codes.FailedPrecondition, "refused")).Once()

		assert.ErrorIs(t, d.uc.Merge(ctx, "source", "target"), apperr.ErrFailedPrecondition)
	})
}

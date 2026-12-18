package usecase_test

import (
	"context"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/usecase"
)

func TestConcertCreationUseCase_RemoveEmptyDiscoveredSeries(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 28, 4, 0, 0, 0, time.UTC)
	dayBefore := now.Add(-24 * time.Hour)

	// Series.DeleteOrphaned decides which Series are empty; the run only
	// asks it for those created more than a day before the run.
	for _, scenario := range []string{"Series emptied by a rejection", "Series of a merged event"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			// @spec components/usecase/series/remove-empty-discovered-series "Series emptied by a rejection"
			// @spec components/usecase/series/remove-empty-discovered-series "Series of a merged event"
			h := newCreationHarness(t)
			h.series.EXPECT().DeleteOrphaned(mock.Anything, dayBefore).Return(1, nil).Once()

			require.NoError(t, h.uc.RemoveEmptyDiscoveredSeries(context.Background(), now))
		})
	}

	t.Run("Removal fails", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/remove-empty-discovered-series "Removal fails"
		h := newCreationHarness(t)
		h.series.EXPECT().DeleteOrphaned(mock.Anything, dayBefore).Return(0, apperr.New(codes.Unavailable, "database down")).Once()

		err := h.uc.RemoveEmptyDiscoveredSeries(context.Background(), now)

		assert.ErrorIs(t, err, apperr.ErrUnavailable, "the run fails; the next day's run removes them")
	})

	// @spec components/usecase/series/remove-empty-discovered-series "Removal fails"
	t.Run("tries a removal that cannot reach the database for an hour, then fails", func(t *testing.T) {
		t.Parallel()
		h := newCreationHarness(t)
		h.series.EXPECT().DeleteOrphaned(mock.Anything, dayBefore).Return(0, apperr.New(codes.Unavailable, "database down")).Times(7)
		f := &retryingFlow{}

		_, err := h.uc.RunRemoveEmptyDiscoveredSeries(context.Background(), f, now)

		require.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.Equal(t, usecase.StepOptions{RetryInterval: time.Minute, MaxTries: 7}, f.options,
			"6 waits of 1 minute doubling: 63 minutes")
	})

	t.Run("the schedule starts the removal on the discovery queue", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/series/remove-empty-discovered-series "Batch being processed"
		h := newCreationHarness(t)
		f := &inlineFlow{}
		before := time.Now()

		_, err := h.uc.ScheduleEmptySeriesRemoval(context.Background(), f, now)

		require.NoError(t, err)
		require.Len(t, f.starts, 1)
		assert.Equal(t, usecase.WorkflowRemoveEmptyDiscoveredSeries, f.starts[0].workflow)
		assert.Equal(t, now, f.starts[0].input)
		assert.Equal(t, usecase.ConcertDiscoveryQueue, f.starts[0].options.Queue,
			"it waits for a batch being processed, which may have emptied a Series it still stores into")
		assert.WithinRange(t, f.starts[0].options.Deadline, before.Add(6*time.Hour), time.Now().Add(6*time.Hour),
			"it gives up 6 hours after it is started")
	})

	t.Run("the scheduled run removes as of its scheduled time", func(t *testing.T) {
		t.Parallel()
		h := newCreationHarness(t)
		h.series.EXPECT().DeleteOrphaned(mock.Anything, dayBefore).Return(0, nil).Once()

		_, err := h.uc.RunRemoveEmptyDiscoveredSeries(context.Background(), &inlineFlow{}, now)

		require.NoError(t, err)
	})
}

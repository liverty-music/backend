package rdb_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/usecase"
)

// seriesLockRounds is how often each race below is run: one round alone may
// happen to run the two calls one after the other.
const seriesLockRounds = 15

// together starts both calls at the same moment and returns their errors.
func together(first, second func() error) (firstErr, secondErr error) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() { <-start; firstErr = first() })
	wg.Go(func() { <-start; secondErr = second() })
	close(start)
	wg.Wait()
	return firstErr, secondErr
}

// assertOneRefused asserts that one of the two calls succeeded and the other
// failed with FailedPrecondition.
func assertOneRefused(t *testing.T, a, b error) {
	t.Helper()
	if a != nil {
		a, b = b, a
	}
	require.NoError(t, a, "one call succeeds")
	require.ErrorIs(t, b, apperr.ErrFailedPrecondition, "the other is refused")
}

// onSale drafts, stocks and publishes the story's concert and returns its
// series and event ids.
func (s *consoleStory) onSale() (string, string) {
	s.t.Helper()
	seriesID, eventID := s.draftConcert()
	seatType, err := s.seatTypes.Create(s.ctx, s.orgID, seriesID, "S席", 8000)
	require.NoError(s.t, err)
	_, _, err = s.series.Publish(s.ctx, s.orgID, seriesID, []string{eventID})
	require.NoError(s.t, err)
	_, err = s.stocks.Create(s.ctx, s.orgID, eventID, seatType.ID, 100)
	require.NoError(s.t, err)
	return seriesID, eventID
}

// createLottery creates a Lottery sale of the event.
func (s *consoleStory) createLottery(seriesID, eventID, name string, start, end time.Time) (*entity.TicketSale, error) {
	return s.sales.Create(s.ctx, s.orgID, usecase.CreateTicketSaleInput{
		TimeZone: "Asia/Tokyo", SeriesID: seriesID, Name: name, Method: entity.TicketSaleMethodLottery,
		SaleStart: start, SaleEnd: end, EventIDs: []string{eventID},
	})
}

// updateConcert saves the story's concert with the start time and visibility.
func (s *consoleStory) updateConcert(seriesID, eventID string, start entity.TimeOfDay, visibility entity.SeriesVisibility) error {
	doors := timeOfDayAt(14, 0)
	_, _, err := s.series.Update(s.ctx, s.orgID, seriesID,
		&entity.Series{Title: "XX 単独公演", Type: entity.SeriesTypeSingle, Visibility: &visibility},
		[]*usecase.DraftEventInput{{
			EventID:   &eventID,
			VenueName: "Zepp Haneda",
			PlaceID:   &s.placeID,
			LocalDate: time.Date(s.eventDay.Year(), 12, 20, 0, 0, 0, 0, time.UTC),
			StartTime: &start,
			OpenTime:  &doors,
		}}, []string{s.artistID})
	return err
}

func TestSeriesLock_TwoSalesOfOneEvent(t *testing.T) {
	t.Parallel()
	// @spec components/usecase/ticket-sale/create "Create button pressed twice"
	db := newTestDB(t)
	open := time.Now().Add(24 * time.Hour).Truncate(time.Hour)
	for range seriesLockRounds {
		s := newConsoleStory(t, db)
		seriesID, eventID := s.onSale()
		create := func() error {
			_, err := s.createLottery(seriesID, eventID, "ファンクラブ先行", open, open.Add(7*24*time.Hour))
			return err
		}

		first, second := together(create, create)

		assertOneRefused(t, first, second)
	}
}

func TestSeriesLock_SaleMovedWhileAnotherIsCreated(t *testing.T) {
	t.Parallel()
	// @spec components/usecase/ticket-sale/set-window "Moved while another sale is created"
	db := newTestDB(t)
	day := func(n int) time.Time {
		return time.Now().Add(time.Duration(n) * 24 * time.Hour).Truncate(time.Hour)
	}
	for range seriesLockRounds {
		s := newConsoleStory(t, db)
		seriesID, eventID := s.onSale()
		sale, err := s.createLottery(seriesID, eventID, "ファンクラブ先行", day(20), day(25))
		require.NoError(t, err)

		moved, created := together(func() error {
			_, err := s.sales.SetWindow(s.ctx, s.orgID, sale.ID, "Asia/Tokyo", day(1), day(10))
			return err
		}, func() error {
			_, err := s.createLottery(seriesID, eventID, "一般", day(5), day(15))
			return err
		})

		assertOneRefused(t, moved, created)
	}
}

func TestSeriesLock_SaleCreatedWhileTheStartTimeChanges(t *testing.T) {
	t.Parallel()
	// @spec components/usecase/ticket-sale/create "Start time changed at the same moment"
	db := newTestDB(t)
	for range seriesLockRounds {
		s := newConsoleStory(t, db)
		seriesID, eventID := s.onSale()

		// The sale ends at 16:00: before the start at 19:00, after the new one.
		end := s.at(16, 0)
		created, updated := together(func() error {
			_, err := s.createLottery(seriesID, eventID, "ファンクラブ先行", end.Add(-10*24*time.Hour), end)
			return err
		}, func() error {
			return s.updateConcert(seriesID, eventID, timeOfDayAt(15, 0), entity.SeriesVisibilityPublic)
		})

		assertOneRefused(t, created, updated)
	}
}

func TestSeriesLock_PublishedWhileTheVisibilityIsEdited(t *testing.T) {
	t.Parallel()
	// @spec components/usecase/series/update "Published while the visibility is edited"
	// @spec components/usecase/series/publish "Made UNLISTED while publishing"
	db := newTestDB(t)
	for range seriesLockRounds {
		s := newConsoleStory(t, db)
		seriesID, eventID := s.draftConcert()

		updated, published := together(func() error {
			return s.updateConcert(seriesID, eventID, timeOfDayAt(19, 0), entity.SeriesVisibilityUnlisted)
		}, func() error {
			_, _, err := s.series.Publish(s.ctx, s.orgID, seriesID, []string{eventID})
			return err
		})

		require.NoError(t, published)
		series, _, err := rdb.NewSeriesRepository(db, testAnnouncer).GetAuthored(s.ctx, seriesID)
		require.NoError(t, err)
		require.NotNil(t, series.Visibility)
		if updated == nil {
			assert.Equal(t, entity.SeriesVisibilityUnlisted, *series.Visibility)
			assert.NotNil(t, series.UnlistedToken, "a published UNLISTED series has a share token")
			continue
		}
		require.ErrorIs(t, updated, apperr.ErrFailedPrecondition)
		assert.Equal(t, entity.SeriesVisibilityPublic, *series.Visibility)
	}
}

func TestSeriesLock_RequirementSetWhileTheSaleIsMovedToNow(t *testing.T) {
	t.Parallel()
	// @spec components/usecase/ticket-sale/set-verification-requirement "Open sale"
	db := newTestDB(t)
	s := newConsoleStory(t, db)
	seriesID, eventID := s.onSale()
	open := time.Now().Add(24 * time.Hour).Truncate(time.Hour)
	sale, err := s.createLottery(seriesID, eventID, "ファンクラブ先行", open, open.Add(24*time.Hour))
	require.NoError(t, err)

	moving, moved := make(chan struct{}), make(chan error, 1)
	go func() {
		moved <- rdb.NewTransactor(db).Run(s.ctx, usecase.LockSeries(seriesID), func(ctx context.Context) error {
			close(moving)
			// Let the change of the requirement reach the lock.
			time.Sleep(200 * time.Millisecond)
			_, err := rdb.NewTicketSaleRepository(db, testAnnouncer).SetWindow(ctx, sale.ID, "Asia/Tokyo",
				time.Now().Add(-time.Minute).Truncate(time.Minute), sale.SaleEndTime)
			return err
		})
	}()
	<-moving

	_, err = s.sales.SetVerificationRequirement(s.ctx, s.orgID, sale.ID, entity.VerificationRequirementJPKIOnly)

	require.NoError(t, <-moved)
	assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
}

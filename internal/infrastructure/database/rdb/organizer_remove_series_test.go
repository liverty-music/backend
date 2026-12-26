package rdb_test

import (
	"context"
	"testing"
	"time"
	"uuid"

	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

func TestOrganizerRepository_RemoveSeries(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	repo := rdb.NewOrganizerRepository(db, testAnnouncer)
	exec := func(t *testing.T, query string, args ...any) {
		t.Helper()
		_, err := db.Pool.Exec(ctx, query, args...)
		require.NoError(t, err, query)
	}
	kept := func(t *testing.T, o deletableOrganizer) {
		t.Helper()
		assert.True(t, rowExists(t, db, `SELECT 1 FROM organizers WHERE id = $1`, o.organizerID), "organizer")
		assert.True(t, rowExists(t, db, `SELECT 1 FROM organizer_artists WHERE organizer_id = $1`, o.organizerID), "association")
		for _, id := range []string{o.coverID, o.unusedID} {
			assert.True(t, rowExists(t, db, `SELECT 1 FROM series_images WHERE id = $1`, id), "series image")
		}
	}

	t.Run("removes the Series and keeps the Organizer and its images, and again changes nothing", func(t *testing.T) {
		// @spec components/entity/organizer/remove-series "Refunded purchase"
		// @spec components/entity/organizer/remove-series "Repeated removal"
		o := seedDeletableOrganizer(t, db, entity.OrganizerStatusDeactivated)
		p := seedPurchase(t, db, o, entity.OrderStatusRefunded, entity.SettlementStatusReversed, false)

		for range 2 {
			require.NoError(t, repo.RemoveSeries(ctx, o.organizerID))

			assert.False(t, rowExists(t, db, `SELECT 1 FROM series WHERE id = $1`, o.seriesID), "series")
			assert.False(t, rowExists(t, db, `SELECT 1 FROM events WHERE id = $1`, o.eventID), "event")
			assertPurchaseRecords(t, db, p, false)
			kept(t, o)
		}
	})

	t.Run("discards the drafts and keeps what discovery found", func(t *testing.T) {
		// @spec components/entity/organizer/remove-series "Discovered event being prepared"
		o := seedDeletableOrganizer(t, db, entity.OrganizerStatusDeactivated)
		venueID := seedVenue(t, db, "prepared-venue-"+uuid.NewV7().String())
		discoveredSeries, discovered, prepared := entity.NewID(), entity.NewID(), entity.NewID()
		exec(t, `INSERT INTO series (id, title, type) VALUES ($1, 'Found Tour', 'TOUR')`, discoveredSeries)
		exec(t, `INSERT INTO events (id, series_id, venue_id, local_event_date, draft_series_id, draft_listed_venue_name, draft_per_account_limit)
			VALUES ($1, $2, $3, '2026-11-21', $4, 'Draft Hall', 4)`, discovered, discoveredSeries, venueID, o.seriesID)
		exec(t, `INSERT INTO events (id, venue_id, local_event_date, draft_series_id, draft_listed_venue_name, draft_per_account_limit)
			VALUES ($1, $2, '2026-11-22', $3, 'Draft Hall', 4)`, prepared, venueID, o.seriesID)
		exec(t, `INSERT INTO ticket_journeys (user_id, event_id, status) VALUES ($1, $2, 1)`, o.followerID, discovered)

		require.NoError(t, repo.RemoveSeries(ctx, o.organizerID))

		assert.True(t, rowExists(t, db, `SELECT 1 FROM events WHERE id = $1 AND series_id IS NOT NULL AND draft_series_id IS NULL`, discovered), "discovered event without its draft")
		assert.True(t, rowExists(t, db, `SELECT 1 FROM ticket_journeys WHERE event_id = $1`, discovered), "journey")
		assert.False(t, rowExists(t, db, `SELECT 1 FROM events WHERE id = $1`, prepared), "event only the organizer knew")
		assert.False(t, rowExists(t, db, `SELECT 1 FROM series WHERE id = $1`, o.seriesID), "series")
	})

	// The discovered event is discarded before the prepared one unless the
	// order is chosen: its id is the smaller.
	t.Run("shows fans no start time of a draft that was never published", func(t *testing.T) {
		// Two shows of one day beside a discovered event need the identity
		// constraint: the former unique index cannot say which time is unknown.
		db := newTestDB(t)
		applyEventIdentityConstraint(t, db)
		repo := rdb.NewOrganizerRepository(db, testAnnouncer)
		exec := func(t *testing.T, query string, args ...any) {
			t.Helper()
			_, err := db.Pool.Exec(ctx, query, args...)
			require.NoError(t, err, query)
		}
		o := seedDeletableOrganizer(t, db, entity.OrganizerStatusDeactivated)
		venueID := seedVenue(t, db, "two-shows-venue-"+uuid.NewV7().String())
		discoveredSeries, discovered, prepared := entity.NewID(), entity.NewID(), entity.NewID()
		exec(t, `INSERT INTO series (id, title, type) VALUES ($1, 'Found Tour', 'TOUR')`, discoveredSeries)
		exec(t, `INSERT INTO events (id, series_id, venue_id, local_event_date, draft_series_id, draft_listed_venue_name, draft_local_start_time, draft_per_account_limit)
			VALUES ($1, $2, $3, '2026-11-23', $4, 'Draft Hall', '14:00', 4)`, discovered, discoveredSeries, venueID, o.seriesID)
		exec(t, `INSERT INTO events (id, venue_id, local_event_date, draft_series_id, draft_listed_venue_name, draft_local_start_time, draft_per_account_limit)
			VALUES ($1, $2, '2026-11-23', $3, 'Draft Hall', '18:00', 4)`, prepared, venueID, o.seriesID)

		require.NoError(t, repo.RemoveSeries(ctx, o.organizerID))

		assert.True(t, rowExists(t, db, `SELECT 1 FROM events WHERE id = $1 AND local_start_time IS NULL`, discovered), "start time stays unknown")
	})

	t.Run("a purchase for a discovered event under another organizer's events is untouched", func(t *testing.T) {
		o := seedDeletableOrganizer(t, db, entity.OrganizerStatusDeactivated)
		other := seedDeletableOrganizer(t, db, entity.OrganizerStatusDeactivated)

		require.NoError(t, repo.RemoveSeries(ctx, o.organizerID))

		assertOrganizerRecords(t, db, other, true)
	})
}

// stepFlow runs the steps of a workflow that has no other use of its Flow.
type stepFlow struct{ usecase.Flow }

func (stepFlow) Step(ctx context.Context, _ string, fn func(context.Context) ([]byte, error), _ ...usecase.StepOption) ([]byte, error) {
	return fn(ctx)
}

// A purchase that starts while an Organizer is being deleted is refused: by the
// time anything outside the database is removed, no event is left to buy a
// ticket for.
func TestOrganizerDeletion_PurchaseWhileItRuns(t *testing.T) {
	// @spec components/usecase/organizer/delete "Purchase while deletion runs"
	// @spec components/entity/organizer/remove-series "Purchase during the removal"
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	o := seedDeletableOrganizer(t, db, entity.OrganizerStatusDeactivated)
	buyer := saleFan(t, db)

	storer := ucmocks.NewMockImageStorer(t)
	storer.EXPECT().DeleteOriginal(mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)
	storer.EXPECT().DeleteVariants(mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)
	organizations := entitymocks.NewMockOrganizationRepository(t)
	var purchaseErr error
	organizations.EXPECT().Delete(mock.Anything, mock.Anything).RunAndReturn(func(context.Context, string) error {
		_, purchaseErr = db.Pool.Exec(ctx, `INSERT INTO orders (id, user_id, ticket_stock_id, ticket_count, provider, status, amount, currency)
			VALUES ($1, $2, $3, 1, 1, 4, 3000, 'JPY')`, entity.NewID(), buyer, string(o.stock.ID))
		return nil
	}).Once()

	logger, err := logging.New()
	require.NoError(t, err)
	workflows := ucmocks.NewMockWorkflows(t)
	uc := usecase.NewOrganizerUseCase(rdb.NewOrganizerRepository(db, testAnnouncer), nil, workflows, nil, nil, organizations,
		rdb.NewSeriesImageRepository(db, testAnnouncer), storer, usecase.StorageBuckets{Internal: "internal", Served: "served"},
		nil, rdb.NewTransactor(db), time.Now, logger)
	var result usecase.DeleteOrganizerResult
	var runErr error
	workflows.EXPECT().Start(mock.Anything, usecase.WorkflowDeleteOrganizer, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(ctx context.Context, _, _ string, in any, _ ...usecase.StartOption) error {
			result, runErr = uc.RunDelete(ctx, stepFlow{}, in.(usecase.DeleteOrganizerRequest))
			return nil
		}).Once()
	workflows.EXPECT().Await(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, _ string, _ time.Duration, out any) error {
			*out.(*usecase.DeleteOrganizerResult) = result
			return runErr
		}).Once()

	err = uc.Delete(ctx, o.organizerID)

	assert.Error(t, purchaseErr, "the purchase is refused")
	require.NoError(t, err, "the deletion completes")
	assert.False(t, rowExists(t, db, `SELECT 1 FROM organizers WHERE id = $1`, o.organizerID), "organizer")
}

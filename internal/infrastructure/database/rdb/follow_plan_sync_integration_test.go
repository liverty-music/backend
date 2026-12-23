package rdb_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	guuid "github.com/google/uuid"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/usecase"
)

// TestFollowPlanSync_Concurrency runs FollowPlanUseCase.Sync against Postgres
// with the payment provider mocked, for the two races design.md "One Sync
// path" names: a follow made while Sync lowers the limit, and two Syncs of
// one subscription handling notices that arrived together.
func TestFollowPlanSync_Concurrency(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	logger, err := logging.New()
	require.NoError(t, err)

	plans := rdb.NewFollowPlanRepository(db)
	follows := rdb.NewFollowRepository(db, testOutbox)
	users := rdb.NewUserRepository(db, testOutbox)

	// seedHall stores a Hall FollowPlan of the fan with a known subscription.
	seedHall := func(t *testing.T, userID string) (customerID, subscriptionID string) {
		t.Helper()
		customerID, subscriptionID = "cus_"+guuid.NewString(), "sub_"+guuid.NewString()
		end := time.Now().Add(20 * 24 * time.Hour)
		require.NoError(t, plans.Upsert(ctx, &entity.FollowPlan{
			UserID: userID, Tier: entity.FollowPlanTierHall, Status: entity.FollowPlanStatusActive,
			PeriodEndTime: &end, ProviderCustomerID: &customerID, ProviderSubscriptionID: &subscriptionID,
		}))
		return customerID, subscriptionID
	}

	t.Run("follow made during Sync", func(t *testing.T) {
		// @spec components/usecase/follow-plan/sync "Plan ends with picks"
		userID, artistID := seedFan(t, db)
		customerID, subscriptionID := seedHall(t, userID)
		seedStoredFollows(t, db, userID, 45)
		ended := &entity.FollowPlanSubscription{
			ProviderSubscriptionID: subscriptionID, ProviderCustomerID: customerID, UserID: userID,
			State: entity.FollowPlanSubscriptionEnded,
		}

		subscriptions := entitymocks.NewMockFollowPlanSubscriptions(t)
		inLock := make(chan struct{})
		var calls atomic.Int32
		subscriptions.EXPECT().GetSubscription(mock.Anything, subscriptionID).
			RunAndReturn(func(context.Context, string) (*entity.FollowPlanSubscription, error) {
				if calls.Add(1) == 2 {
					// The second read runs under the fan's lock: let the
					// follow reach that lock before Sync goes on.
					close(inLock)
					time.Sleep(200 * time.Millisecond)
				}
				return ended, nil
			}).Times(2)
		uc := usecase.NewFollowPlanUseCase(plans, subscriptions, follows, users, rdb.NewTransactor(db), "https://example.test/plan", true, time.Now, logger)

		syncDone := make(chan error, 1)
		go func() { syncDone <- uc.Sync(ctx, subscriptionID) }()
		<-inLock
		followErr := follows.Follow(ctx, userID, artistID)

		require.NoError(t, <-syncDone)
		assert.ErrorIs(t, followErr, apperr.ErrFailedPrecondition)
		assert.Equal(t, 30, followCount(t, db, userID))
		plan, err := plans.GetByUserID(ctx, userID)
		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierLiveHouse, plan.Tier)
	})

	t.Run("picks saved while the plan ends", func(t *testing.T) {
		userID, _ := seedFan(t, db)
		customerID, subscriptionID := seedHall(t, userID)
		ids := seedStoredFollows(t, db, userID, 45)
		ended := &entity.FollowPlanSubscription{
			ProviderSubscriptionID: subscriptionID, ProviderCustomerID: customerID, UserID: userID,
			State: entity.FollowPlanSubscriptionEnded,
		}
		subscriptions := entitymocks.NewMockFollowPlanSubscriptions(t)
		inLock := make(chan struct{})
		var calls atomic.Int32
		subscriptions.EXPECT().GetSubscription(mock.Anything, subscriptionID).
			RunAndReturn(func(context.Context, string) (*entity.FollowPlanSubscription, error) {
				if calls.Add(1) == 2 {
					close(inLock)
					time.Sleep(200 * time.Millisecond)
				}
				return ended, nil
			}).Times(2)
		uc := usecase.NewFollowPlanUseCase(plans, subscriptions, follows, users, rdb.NewTransactor(db), "https://example.test/plan", true, time.Now, logger)

		syncDone := make(chan error, 1)
		go func() { syncDone <- uc.Sync(ctx, subscriptionID) }()
		<-inLock
		pickErr := uc.SetKeptArtists(ctx, userID, ids[:30])

		require.NoError(t, <-syncDone)
		// The picks waited for the end and were refused on the LiveHouse plan.
		assert.ErrorIs(t, pickErr, apperr.ErrFailedPrecondition)
		plan, err := plans.GetByUserID(ctx, userID)
		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierLiveHouse, plan.Tier)
		assert.Empty(t, plan.KeptArtistIDs)
	})

	t.Run("two Syncs store the later provider state", func(t *testing.T) {
		// @spec components/usecase/follow-plan/sync "Scheduled end and its withdrawal handled at once"
		userID, _ := seedFan(t, db)
		customerID, subscriptionID := seedHall(t, userID)
		period := time.Now().Add(20 * 24 * time.Hour)
		state := func(next *entity.FollowPlanTier) *entity.FollowPlanSubscription {
			return &entity.FollowPlanSubscription{
				ProviderSubscriptionID: subscriptionID, ProviderCustomerID: customerID, UserID: userID,
				State: entity.FollowPlanSubscriptionActive, Tier: entity.FollowPlanTierHall,
				NextTier: next, PeriodEndTime: &period,
			}
		}
		liveHouse := entity.FollowPlanTierLiveHouse
		scheduled, withdrawn := state(&liveHouse), state(nil)

		// The provider first reports the scheduled end, then its withdrawal.
		// The first Sync reads the scheduled end and is held until the second
		// Sync, which reads only the withdrawal, has finished.
		var mu sync.Mutex
		current := scheduled
		firstRead, secondDone := make(chan struct{}), make(chan struct{})
		var calls atomic.Int32
		subscriptions := entitymocks.NewMockFollowPlanSubscriptions(t)
		subscriptions.EXPECT().GetSubscription(mock.Anything, subscriptionID).
			RunAndReturn(func(context.Context, string) (*entity.FollowPlanSubscription, error) {
				mu.Lock()
				got := current
				mu.Unlock()
				if calls.Add(1) == 1 {
					close(firstRead)
					<-secondDone
				}
				return got, nil
			}).Times(4)
		uc := usecase.NewFollowPlanUseCase(plans, subscriptions, follows, users, rdb.NewTransactor(db), "https://example.test/plan", true, time.Now, logger)

		firstErr := make(chan error, 1)
		go func() { firstErr <- uc.Sync(ctx, subscriptionID) }()
		<-firstRead
		mu.Lock()
		current = withdrawn
		mu.Unlock()
		require.NoError(t, uc.Sync(ctx, subscriptionID))
		close(secondDone)
		require.NoError(t, <-firstErr)

		plan, err := plans.GetByUserID(ctx, userID)
		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierHall, plan.Tier)
		assert.Nil(t, plan.NextTier, "the stale scheduled end must not overwrite its withdrawal")
	})
}

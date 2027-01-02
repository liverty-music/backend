package rdb_test

import (
	"bytes"
	"context"
	"strings"
	"sync"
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

// TestFollowPlanSync_Concurrency runs FollowPlanUseCase.RunSync against
// Postgres with the payment provider mocked, for what the fan's lock orders: a
// follow or picks made while Sync lowers the limit, and Syncs of two
// subscriptions of one fan. The Syncs of one subscription are ordered by the
// workflow engine (internal/infrastructure/workflow).
func TestFollowPlanSync_Concurrency(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	logger, err := logging.New()
	require.NoError(t, err)

	plans := rdb.NewFollowPlanRepository(db, testAnnouncer)
	follows := rdb.NewFollowRepository(db, testAnnouncer)
	users := rdb.NewUserRepository(db, testAnnouncer)

	newUseCase := func(plans entity.FollowPlanRepository, subscriptions entity.FollowPlanSubscriptions, logger *logging.Logger) usecase.FollowPlanUseCase {
		return usecase.NewFollowPlanUseCase(usecase.FollowPlanDeps{
			Plans: plans, Subscriptions: subscriptions, Follows: follows, Users: users, Transactor: rdb.NewTransactor(db), Now: time.Now, Logger: logger,
		})
	}
	runSync := func(uc usecase.FollowPlanUseCase, subscriptionID string) error {
		_, err := uc.RunSync(ctx, inlineFlow{}, usecase.SyncFollowPlanRequest{ProviderSubscriptionID: subscriptionID})
		return err
	}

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
		subscriptions.EXPECT().GetSubscription(mock.Anything, subscriptionID).Return(ended, nil).Once()
		held := &signallingPlans{FollowPlanRepository: plans, inLock: make(chan struct{})}
		uc := newUseCase(held, subscriptions, logger)

		syncDone := make(chan error, 1)
		go func() { syncDone <- runSync(uc, subscriptionID) }()
		<-held.inLock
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
		subscriptions.EXPECT().GetSubscription(mock.Anything, subscriptionID).Return(ended, nil).Once()
		held := &signallingPlans{FollowPlanRepository: plans, inLock: make(chan struct{})}
		uc := newUseCase(held, subscriptions, logger)

		syncDone := make(chan error, 1)
		go func() { syncDone <- runSync(uc, subscriptionID) }()
		<-held.inLock
		pickErr := uc.SetKeptArtists(ctx, userID, ids[:30])

		require.NoError(t, <-syncDone)
		// The picks waited for the end and were refused on the LiveHouse plan.
		assert.ErrorIs(t, pickErr, apperr.ErrFailedPrecondition)
		plan, err := plans.GetByUserID(ctx, userID)
		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierLiveHouse, plan.Tier)
		assert.Empty(t, plan.KeptArtistIDs)
	})

	t.Run("follow made while the payment provider changes the tier", func(t *testing.T) {
		// @spec components/infrastructure/backend/process/database-decisions "Payment provider slow during a tier change"
		userID, artistID := seedFan(t, db)
		customerID, subscriptionID := seedHall(t, userID)
		subscriptions := entitymocks.NewMockFollowPlanSubscriptions(t)
		subscriptions.EXPECT().GetSubscription(mock.Anything, subscriptionID).Return(&entity.FollowPlanSubscription{
			ProviderSubscriptionID: subscriptionID, ProviderCustomerID: customerID, UserID: userID,
			State: entity.FollowPlanSubscriptionActive, Tier: entity.FollowPlanTierHall,
		}, nil)
		subscriptions.EXPECT().ChangeSubscription(mock.Anything, mock.Anything, subscriptionID, entity.FollowPlanTierHall, entity.FollowPlanTierArena, mock.Anything).
			RunAndReturn(func(ctx context.Context, _, _ string, _, _ entity.FollowPlanTier, _ *time.Time) error {
				// The provider has not answered yet: a follow that waited for
				// it would never end.
				ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				assert.NoError(t, follows.Follow(ctx, userID, artistID))
				return nil
			}).Once()

		got, err := newUseCase(plans, subscriptions, logger).RunChange(ctx, inlineFlow{}, usecase.ChangeFollowPlanRequest{
			ChangeID: guuid.NewString(), UserID: userID, ProviderSubscriptionID: subscriptionID, Tier: entity.FollowPlanTierArena,
		})

		require.NoError(t, err)
		assert.Nil(t, got.Refusal)
	})

	t.Run("two subscriptions become paid at once", func(t *testing.T) {
		// @spec components/usecase/follow-plan/sync "Two subscriptions of one fan become paid at once"
		for range 10 {
			userID, _ := seedFan(t, db)
			customerID := "cus_" + guuid.NewString()
			ids := []string{"sub_" + guuid.NewString(), "sub_" + guuid.NewString()}
			end := time.Now().Add(20 * 24 * time.Hour)
			subscriptions := entitymocks.NewMockFollowPlanSubscriptions(t)
			for _, id := range ids {
				subscriptions.EXPECT().GetSubscription(mock.Anything, id).Return(&entity.FollowPlanSubscription{
					ProviderSubscriptionID: id, ProviderCustomerID: customerID, UserID: userID,
					State: entity.FollowPlanSubscriptionActive, Tier: entity.FollowPlanTierHall, PeriodEndTime: &end,
				}, nil).Once()
			}
			var logs bytes.Buffer
			logger, err := logging.New(logging.WithWriter(&logs), logging.WithFormat(logging.FormatJSON))
			require.NoError(t, err)
			uc := newUseCase(plans, subscriptions, logger)

			errs := make(chan error, len(ids))
			for _, id := range ids {
				go func() { errs <- runSync(uc, id) }()
			}
			for range ids {
				require.NoError(t, <-errs)
			}

			plan, err := plans.GetByUserID(ctx, userID)
			require.NoError(t, err)
			require.NotNil(t, plan.ProviderSubscriptionID)
			assert.Contains(t, ids, *plan.ProviderSubscriptionID)
			assert.Equal(t, 1, strings.Count(logs.String(), "a second paid follow plan subscription"), "the other one is reported")
		}
	})
}

// signallingPlans tells when a transaction that holds the fan's lock reads the
// FollowPlan, and gives the other side time to reach the lock.
type signallingPlans struct {
	entity.FollowPlanRepository
	once   sync.Once
	inLock chan struct{}
}

func (p *signallingPlans) GetByUserID(ctx context.Context, userID string) (*entity.FollowPlan, error) {
	p.once.Do(func() {
		close(p.inLock)
		time.Sleep(200 * time.Millisecond)
	})
	return p.FollowPlanRepository.GetByUserID(ctx, userID)
}

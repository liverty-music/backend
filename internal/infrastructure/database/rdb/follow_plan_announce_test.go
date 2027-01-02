package rdb_test

import (
	"context"
	"testing"
	"time"

	guuid "github.com/google/uuid"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
)

func TestFollowPlanRepository_UpsertAnnounces(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	plans := rdb.NewFollowPlanRepository(db, testAnnouncer)

	// changesOf returns the plan changes announced for the fan after mark.
	changesOf := func(t *testing.T, mark, userID string) []*entityv1.FollowPlan {
		t.Helper()
		return announcedAbout(t, db, mark, entity.SubjectFollowPlanChanged, userID, func() *entityv1.FollowPlan { return &entityv1.FollowPlan{} })
	}
	// paying seeds a fan at tier and returns the stored plan and a mark after it.
	paying := func(t *testing.T, tier entity.FollowPlanTier) (*entity.FollowPlan, string) {
		t.Helper()
		userID, _ := seedFan(t, db)
		seedPaidPlan(t, plans, userID, tier)
		plan, err := plans.GetByUserID(ctx, userID)
		require.NoError(t, err)
		return plan, announcementMark(t, db)
	}

	t.Run("first paid plan", func(t *testing.T) {
		// @spec components/entity/follow-plan/upsert "First paid plan is announced"
		userID, _ := seedFan(t, db)
		mark := announcementMark(t, db)

		seedPaidPlan(t, plans, userID, entity.FollowPlanTierHall)

		got := changesOf(t, mark, userID)
		require.Len(t, got, 1)
		assert.Equal(t, entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_HALL, got[0].GetTier())
		assert.Equal(t, entityv1.FollowPlanStatus_FOLLOW_PLAN_STATUS_ACTIVE, got[0].GetStatus())
		assert.Equal(t, entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_UNSPECIFIED, got[0].GetNextTier())
	})

	t.Run("scheduled end", func(t *testing.T) {
		// @spec components/entity/follow-plan/upsert "Scheduled end is announced"
		plan, mark := paying(t, entity.FollowPlanTierHall)
		next := entity.FollowPlanTierLiveHouse
		plan.NextTier = &next

		require.NoError(t, plans.Upsert(ctx, plan))

		got := changesOf(t, mark, plan.UserID)
		require.Len(t, got, 1)
		assert.Equal(t, entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_HALL, got[0].GetTier())
		assert.Equal(t, entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_LIVE_HOUSE, got[0].GetNextTier())
	})

	t.Run("failed payment", func(t *testing.T) {
		// @spec components/entity/follow-plan/upsert "Failed payment is announced"
		plan, mark := paying(t, entity.FollowPlanTierArena)
		plan.Status = entity.FollowPlanStatusPaymentFailed

		require.NoError(t, plans.Upsert(ctx, plan))

		got := changesOf(t, mark, plan.UserID)
		require.Len(t, got, 1)
		assert.Equal(t, entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_ARENA, got[0].GetTier())
		assert.Equal(t, entityv1.FollowPlanStatus_FOLLOW_PLAN_STATUS_PAYMENT_FAILED, got[0].GetStatus())
	})

	t.Run("renewal", func(t *testing.T) {
		// @spec components/entity/follow-plan/upsert "Renewal announces nothing"
		plan, _ := paying(t, entity.FollowPlanTierHall)
		next := entity.FollowPlanTierLiveHouse
		plan.NextTier = &next
		require.NoError(t, plans.Upsert(ctx, plan))
		mark := announcementMark(t, db)
		// Another value of the same next tier: it is compared, not its address.
		same, later := next, plan.PeriodEndTime.Add(30*24*time.Hour)
		plan.NextTier, plan.PeriodEndTime = &same, &later

		require.NoError(t, plans.Upsert(ctx, plan))

		assert.Empty(t, changesOf(t, mark, plan.UserID))
	})

	t.Run("first customer id", func(t *testing.T) {
		// @spec components/entity/follow-plan/upsert "First customer id announces nothing"
		userID, _ := seedFan(t, db)
		mark := announcementMark(t, db)
		plan := entity.NewFollowPlan(userID)
		plan.ProviderCustomerID = new("cus_" + guuid.NewString())

		require.NoError(t, plans.Upsert(ctx, plan))

		assert.Empty(t, changesOf(t, mark, userID))
	})

	t.Run("announcement cannot be recorded", func(t *testing.T) {
		// @spec components/entity/follow-plan/upsert "Plan change cannot be recorded"
		userID, _ := seedFan(t, db)
		plan := entity.NewFollowPlan(userID)
		require.NoError(t, plans.Upsert(ctx, plan))
		plan.Tier = entity.FollowPlanTierHall

		err := rdb.NewFollowPlanRepository(db, failingAnnouncer{}).Upsert(ctx, plan)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		stored, err := plans.GetByUserID(ctx, userID)
		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierLiveHouse, stored.Tier)
	})
}

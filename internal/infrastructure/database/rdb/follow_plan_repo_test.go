package rdb_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	guuid "github.com/google/uuid"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
)

// seedFollows makes the user follow n new artists through the repository and
// returns their ids.
func seedFollows(t *testing.T, db *rdb.Database, repo *rdb.FollowRepository, userID string, n int) []string {
	t.Helper()
	ctx := context.Background()
	ids := make([]string, n)
	for i := range n {
		ids[i] = seedArtist(t, db, "Artist "+guuid.NewString(), guuid.NewString())
		require.NoError(t, repo.Follow(ctx, userID, ids[i]))
	}
	return ids
}

// seedStoredFollows inserts n follows directly, without counting toward the
// daily cap, so a test can set up more follows than one day allows.
func seedStoredFollows(t *testing.T, db *rdb.Database, userID string, n int) []string {
	t.Helper()
	ids := make([]string, n)
	for i := range n {
		ids[i] = seedArtist(t, db, "Artist "+guuid.NewString(), guuid.NewString())
		_, err := db.Pool.Exec(context.Background(),
			`INSERT INTO followed_artists (user_id, artist_id) VALUES ($1, $2)`, userID, ids[i])
		require.NoError(t, err)
	}
	return ids
}

// seedNewFollowRecords records n new follows of the user at at.
func seedNewFollowRecords(t *testing.T, db *rdb.Database, userID string, n int, at time.Time) {
	t.Helper()
	_, err := db.Pool.Exec(context.Background(),
		`INSERT INTO follow_creations (user_id, create_time) SELECT $1, $2 FROM generate_series(1, $3)`, userID, at, n)
	require.NoError(t, err)
}

func followCount(t *testing.T, db *rdb.Database, userID string) int {
	t.Helper()
	var n int
	require.NoError(t, db.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM followed_artists WHERE user_id = $1`, userID).Scan(&n))
	return n
}

func seedPaidPlan(t *testing.T, plans *rdb.FollowPlanRepository, userID string, tier entity.FollowPlanTier) {
	t.Helper()
	end := time.Now().Add(20 * 24 * time.Hour)
	customer, subscription := "cus_"+guuid.NewString(), "sub_"+guuid.NewString()
	require.NoError(t, plans.Upsert(context.Background(), &entity.FollowPlan{
		UserID: userID, Tier: tier, Status: entity.FollowPlanStatusActive,
		PeriodEndTime: &end, ProviderCustomerID: &customer, ProviderSubscriptionID: &subscription,
	}))
}

// startOfTodayJST is 00:00 JST of the current day.
func startOfTodayJST() time.Time {
	jst := time.FixedZone("JST", 9*60*60)
	now := time.Now().In(jst)
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, jst)
}

func TestFollowRepository_Follow_Limits(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	follows := rdb.NewFollowRepository(db, testOutbox)
	plans := rdb.NewFollowPlanRepository(db)

	t.Run("repeat follow at the limit", func(t *testing.T) {
		// @spec components/entity/follow/follow "Repeat follow at the limit"
		userID, _ := seedFan(t, db)
		ids := seedStoredFollows(t, db, userID, 30)

		err := follows.Follow(ctx, userID, ids[0])

		assert.ErrorIs(t, err, apperr.ErrAlreadyExists)
	})

	t.Run("at the limit", func(t *testing.T) {
		// @spec components/entity/follow/follow "At the limit"
		userID, artistID := seedFan(t, db)
		seedStoredFollows(t, db, userID, 30)

		err := follows.Follow(ctx, userID, artistID)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Equal(t, 30, followCount(t, db, userID))
	})

	t.Run("paying fan at hall", func(t *testing.T) {
		// @spec components/entity/follow/follow "Paying fan at Hall"
		userID, artistID := seedFan(t, db)
		seedStoredFollows(t, db, userID, 30)
		seedPaidPlan(t, plans, userID, entity.FollowPlanTierHall)

		require.NoError(t, follows.Follow(ctx, userID, artistID))

		assert.Equal(t, 31, followCount(t, db, userID))
	})

	t.Run("unknown fan", func(t *testing.T) {
		artistID := seedArtist(t, db, "Artist "+guuid.NewString(), guuid.NewString())

		err := follows.Follow(ctx, entity.NewID(), artistID)

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("two follows at once at 29", func(t *testing.T) {
		// @spec components/entity/follow/follow "Two follows at once at 29"
		userID, first := seedFan(t, db)
		second := seedArtist(t, db, "Artist "+guuid.NewString(), guuid.NewString())
		seedStoredFollows(t, db, userID, 29)

		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i, a := range []string{first, second} {
			wg.Go(func() { errs[i] = follows.Follow(ctx, userID, a) })
		}
		wg.Wait()

		failed := 0
		for _, err := range errs {
			if err != nil {
				assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
				failed++
			}
		}
		assert.Equal(t, 1, failed, "exactly one follow is refused")
		assert.Equal(t, 30, followCount(t, db, userID))
	})

	t.Run("follow while the plan drops", func(t *testing.T) {
		// @spec components/entity/follow/follow "Follow while the plan drops"
		userID, artistID := seedFan(t, db)
		seedPaidPlan(t, plans, userID, entity.FollowPlanTierHall)
		ids := seedStoredFollows(t, db, userID, 45)

		syncStarted, followDone := make(chan struct{}), make(chan error, 1)
		var syncErr error
		var wg sync.WaitGroup
		wg.Go(func() {
			syncErr = plans.Serialize(ctx, userID, func(ctx context.Context) error {
				close(syncStarted)
				// Let the follow reach the lock before the plan drops.
				time.Sleep(200 * time.Millisecond)
				for _, id := range ids[30:] {
					if err := follows.Unfollow(ctx, userID, id); err != nil {
						return err
					}
				}
				return plans.Upsert(ctx, entity.NewFollowPlan(userID))
			})
		})
		<-syncStarted
		followDone <- follows.Follow(ctx, userID, artistID)
		wg.Wait()

		require.NoError(t, syncErr)
		assert.ErrorIs(t, <-followDone, apperr.ErrFailedPrecondition)
		assert.LessOrEqual(t, followCount(t, db, userID), 30)
	})

	t.Run("51st new follow of the day", func(t *testing.T) {
		// @spec components/entity/follow/follow "51st new follow of the day"
		userID, artistID := seedFan(t, db)
		seedPaidPlan(t, plans, userID, entity.FollowPlanTierArena)
		ids := seedFollows(t, db, follows, userID, 50)
		for _, id := range ids[:40] {
			require.NoError(t, follows.Unfollow(ctx, userID, id))
		}

		err := follows.Follow(ctx, userID, artistID)

		assert.ErrorIs(t, err, apperr.ErrResourceExhausted)
		assert.Equal(t, 10, followCount(t, db, userID))
	})

	t.Run("next day", func(t *testing.T) {
		// @spec components/entity/follow/follow "Next day"
		userID, artistID := seedFan(t, db)
		seedNewFollowRecords(t, db, userID, 50, startOfTodayJST().Add(-time.Minute))

		require.NoError(t, follows.Follow(ctx, userID, artistID))
	})
}

func TestFollowPlanRepository(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	plans := rdb.NewFollowPlanRepository(db)

	t.Run("fan with a follow plan", func(t *testing.T) {
		// @spec components/entity/follow-plan/get-by-user-id "Fan with a FollowPlan"
		userID, _ := seedFan(t, db)
		seedPaidPlan(t, plans, userID, entity.FollowPlanTierHall)

		got, err := plans.GetByUserID(ctx, userID)

		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierHall, got.Tier)
		require.NotNil(t, got.PeriodEndTime)
		assert.WithinDuration(t, time.Now().Add(20*24*time.Hour), *got.PeriodEndTime, time.Minute)
		assert.NotNil(t, got.ProviderCustomerID)
		assert.NotNil(t, got.ProviderSubscriptionID)
	})

	t.Run("fan without a follow plan", func(t *testing.T) {
		// @spec components/entity/follow-plan/get-by-user-id "Fan without a FollowPlan"
		userID, _ := seedFan(t, db)

		_, err := plans.GetByUserID(ctx, userID)

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("first paid plan", func(t *testing.T) {
		// @spec components/entity/follow-plan/upsert "First paid plan"
		userID, _ := seedFan(t, db)

		seedPaidPlan(t, plans, userID, entity.FollowPlanTierHall)

		got, err := plans.GetByUserID(ctx, userID)
		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierHall, got.Tier)
		assert.Empty(t, got.KeptArtistIDs)
	})

	t.Run("picks survive an update", func(t *testing.T) {
		// @spec components/entity/follow-plan/upsert "Picks survive an update"
		userID, _ := seedFan(t, db)
		seedPaidPlan(t, plans, userID, entity.FollowPlanTierArena)
		picks := make([]string, 40)
		for i := range picks {
			picks[i] = entity.NewID()
		}
		require.NoError(t, plans.SetKeptArtists(ctx, userID, picks))
		plan, err := plans.GetByUserID(ctx, userID)
		require.NoError(t, err)
		hall := entity.FollowPlanTierHall
		plan.NextTier = &hall

		require.NoError(t, plans.Upsert(ctx, plan))

		got, err := plans.GetByUserID(ctx, userID)
		require.NoError(t, err)
		require.NotNil(t, got.NextTier)
		assert.Equal(t, entity.FollowPlanTierHall, *got.NextTier)
		assert.ElementsMatch(t, picks, got.KeptArtistIDs)
	})

	t.Run("unknown fan", func(t *testing.T) {
		// @spec components/entity/follow-plan/upsert "Unknown fan"
		userID := entity.NewID()

		err := plans.Upsert(ctx, entity.NewFollowPlan(userID))

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		_, err = plans.GetByUserID(ctx, userID)
		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("subscription stored for another fan", func(t *testing.T) {
		first, _ := seedFan(t, db)
		second, _ := seedFan(t, db)
		seedPaidPlan(t, plans, first, entity.FollowPlanTierHall)
		stored, err := plans.GetByUserID(ctx, first)
		require.NoError(t, err)
		taken := *stored
		taken.UserID = second

		err = plans.Upsert(ctx, &taken)

		assert.ErrorIs(t, err, apperr.ErrAlreadyExists)
	})

	t.Run("fan picks 30 artists", func(t *testing.T) {
		// @spec components/entity/follow-plan/set-kept-artists "Fan picks 30 artists"
		userID, _ := seedFan(t, db)
		seedPaidPlan(t, plans, userID, entity.FollowPlanTierHall)
		old := make([]string, 12)
		for i := range old {
			old[i] = entity.NewID()
		}
		require.NoError(t, plans.SetKeptArtists(ctx, userID, old))
		picks := make([]string, 30)
		for i := range picks {
			picks[i] = entity.NewID()
		}

		require.NoError(t, plans.SetKeptArtists(ctx, userID, picks))

		got, err := plans.GetByUserID(ctx, userID)
		require.NoError(t, err)
		assert.ElementsMatch(t, picks, got.KeptArtistIDs)
		assert.Equal(t, entity.FollowPlanTierHall, got.Tier)
	})

	t.Run("picks cleared", func(t *testing.T) {
		// @spec components/entity/follow-plan/set-kept-artists "Picks cleared"
		userID, _ := seedFan(t, db)
		seedPaidPlan(t, plans, userID, entity.FollowPlanTierHall)
		require.NoError(t, plans.SetKeptArtists(ctx, userID, []string{entity.NewID()}))

		require.NoError(t, plans.SetKeptArtists(ctx, userID, nil))

		got, err := plans.GetByUserID(ctx, userID)
		require.NoError(t, err)
		assert.Empty(t, got.KeptArtistIDs)
	})

	t.Run("fan without a follow plan picks", func(t *testing.T) {
		// @spec components/entity/follow-plan/set-kept-artists "Fan without a FollowPlan"
		userID, _ := seedFan(t, db)

		err := plans.SetKeptArtists(ctx, userID, []string{entity.NewID()})

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("too many picks", func(t *testing.T) {
		userID, _ := seedFan(t, db)
		seedPaidPlan(t, plans, userID, entity.FollowPlanTierArena)
		picks := make([]string, 101)
		for i := range picks {
			picks[i] = entity.NewID()
		}

		err := plans.SetKeptArtists(ctx, userID, picks)

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	t.Run("serialize rolls back every write when fn fails", func(t *testing.T) {
		follows := rdb.NewFollowRepository(db, testOutbox)
		userID, artistID := seedFan(t, db)
		seedPaidPlan(t, plans, userID, entity.FollowPlanTierHall)
		require.NoError(t, follows.Follow(ctx, userID, artistID))
		boom := errors.New("boom")

		err := plans.Serialize(ctx, userID, func(ctx context.Context) error {
			if err := follows.Unfollow(ctx, userID, artistID); err != nil {
				return err
			}
			if err := plans.Upsert(ctx, entity.NewFollowPlan(userID)); err != nil {
				return err
			}
			return boom
		})

		assert.ErrorIs(t, err, boom)
		assert.Equal(t, 1, followCount(t, db, userID))
		got, err := plans.GetByUserID(ctx, userID)
		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierHall, got.Tier)
	})

	t.Run("serialize for an unknown fan", func(t *testing.T) {
		ran := false
		err := plans.Serialize(ctx, entity.NewID(), func(context.Context) error { ran = true; return nil })

		assert.ErrorIs(t, err, apperr.ErrNotFound)
		assert.False(t, ran)
	})
}

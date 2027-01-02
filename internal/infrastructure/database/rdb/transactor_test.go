package rdb_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
)

func TestTransactor_Lock(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	transactor := rdb.NewTransactor(db)
	plans := rdb.NewFollowPlanRepository(db, testAnnouncer)
	follows := rdb.NewFollowRepository(db, testAnnouncer)

	t.Run("a failure rolls back every write", func(t *testing.T) {
		// @spec components/infrastructure/backend/process/database-decisions "Process stops between two writes of one decision"
		userID, artistID := seedFan(t, db)
		seedPaidPlan(t, plans, userID, entity.FollowPlanTierHall)
		require.NoError(t, follows.Follow(ctx, userID, artistID))
		boom := errors.New("boom")

		err := transactor.LockUser(ctx, entity.UserID(userID), func(ctx context.Context) error {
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

	t.Run("a second run waits and reads what the first wrote", func(t *testing.T) {
		userID, _ := seedFan(t, db)
		lock := entity.UserID(userID)
		inFirst, firstDone := make(chan struct{}), make(chan error, 1)
		go func() {
			firstDone <- transactor.LockUser(ctx, lock, func(ctx context.Context) error {
				close(inFirst)
				// Let the second run reach the lock before this one writes.
				time.Sleep(200 * time.Millisecond)
				plan := entity.NewFollowPlan(userID)
				plan.Tier = entity.FollowPlanTierArena
				return plans.Upsert(ctx, plan)
			})
		}()
		<-inFirst

		var read *entity.FollowPlan
		err := transactor.LockUser(ctx, lock, func(ctx context.Context) error {
			var err error
			read, err = plans.GetByUserID(ctx, userID)
			return err
		})

		require.NoError(t, <-firstDone)
		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierArena, read.Tier)
	})

	locks := map[string]func(id string, fn func(context.Context) error) error{
		"series": func(id string, fn func(context.Context) error) error { return transactor.LockSeries(ctx, id, fn) },
		"user": func(id string, fn func(context.Context) error) error {
			return transactor.LockUser(ctx, entity.UserID(id), fn)
		},
		"organizer": func(id string, fn func(context.Context) error) error { return transactor.LockOrganizer(ctx, id, fn) },
		"artist":    func(id string, fn func(context.Context) error) error { return transactor.LockArtist(ctx, id, fn) },
		"concert candidate": func(id string, fn func(context.Context) error) error {
			return transactor.LockConcertCandidate(ctx, id, fn)
		},
	}

	t.Run("a missing record of any kind", func(t *testing.T) {
		id := entity.NewID()
		for name, lock := range locks {
			ran := false
			err := lock(id, func(context.Context) error { ran = true; return nil })

			assert.ErrorIs(t, err, apperr.ErrNotFound, name)
			assert.False(t, ran, name)
		}
	})

	t.Run("a lock that names no record", func(t *testing.T) {
		for name, lock := range locks {
			err := lock("", func(context.Context) error { return nil })

			assert.ErrorIs(t, err, apperr.ErrInvalidArgument, name)
		}
	})
}

func TestTransactor_Attempt(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	transactor := rdb.NewTransactor(db)
	follows := rdb.NewFollowRepository(db, testAnnouncer)

	t.Run("stores what fn wrote", func(t *testing.T) {
		userID, artistID := seedFan(t, db)
		require.NoError(t, transactor.Attempt(ctx, func(ctx context.Context) error { return follows.Follow(ctx, userID, artistID) }))
		assert.Equal(t, 1, followCount(t, db, userID))
	})

	t.Run("a failure undoes what fn wrote and is returned", func(t *testing.T) {
		userID, artistID := seedFan(t, db)
		boom := errors.New("boom")
		err := transactor.Attempt(ctx, func(ctx context.Context) error {
			if err := follows.Follow(ctx, userID, artistID); err != nil {
				return err
			}
			return boom
		})
		assert.ErrorIs(t, err, boom)
		assert.Zero(t, followCount(t, db, userID))
	})
}

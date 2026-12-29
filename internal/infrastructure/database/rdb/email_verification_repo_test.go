package rdb_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
)

// newVerificationFan stores a User with the given email, not verified.
func newVerificationFan(t *testing.T, users *rdb.UserRepository, email string) *entity.User {
	t.Helper()
	params := newUniqueUser()
	if email != "" {
		params.Email = email
	}
	user, err := users.Create(context.Background(), params)
	require.NoError(t, err)
	return user
}

func TestEmailVerificationRepository_CreateAndGet(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	users := rdb.NewUserRepository(db, testAnnouncer)
	repo := rdb.NewEmailVerificationRepository(db, testAnnouncer)

	t.Run("first one", func(t *testing.T) {
		// @spec components/entity/email-verification/create "First one"
		// @spec components/entity/email-verification/get "Still in progress"
		// @spec components/entity/email-verification/get-by-user-id "One in progress"
		// @spec components/entity/user "New User"
		fan := newVerificationFan(t, users, "")
		assert.False(t, fan.EmailVerified)

		v, err := repo.Create(ctx, fan.ID, "new@example.com")

		require.NoError(t, err)
		assert.Zero(t, v.Attempts)
		assert.Equal(t, fan.ID, v.UserID)
		assert.Equal(t, "new@example.com", v.Email)
		assert.False(t, v.CreateTime.IsZero())
		got, err := repo.Get(ctx, v.ID)
		require.NoError(t, err)
		assert.Equal(t, v, got)
		byUser, err := repo.GetByUserID(ctx, fan.ID)
		require.NoError(t, err)
		assert.Equal(t, v, byUser)
	})

	t.Run("asked again", func(t *testing.T) {
		// @spec components/entity/email-verification/create "Asked again"
		// @spec components/entity/email-verification/get "Replaced"
		fan := newVerificationFan(t, users, "")
		first, err := repo.Create(ctx, fan.ID, fan.Email)
		require.NoError(t, err)

		second, err := repo.Create(ctx, fan.ID, fan.Email)

		require.NoError(t, err)
		assert.NotEqual(t, first.ID, second.ID)
		_, err = repo.Get(ctx, first.ID)
		assert.ErrorIs(t, err, apperr.ErrNotFound)
		got, err := repo.GetByUserID(ctx, fan.ID)
		require.NoError(t, err)
		assert.Equal(t, second.ID, got.ID)
	})

	t.Run("unknown user", func(t *testing.T) {
		// @spec components/entity/email-verification/create "Unknown User"
		id := entity.NewID()

		_, err := repo.Create(ctx, id, "new@example.com")

		assert.ErrorIs(t, err, apperr.ErrNotFound)
		_, err = repo.GetByUserID(ctx, id)
		// @spec components/entity/email-verification/get-by-user-id "None"
		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("address too long", func(t *testing.T) {
		fan := newVerificationFan(t, users, "")

		_, err := repo.Create(ctx, fan.ID, strings.Repeat("a", 154)+"@example.com")

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	t.Run("gone with the user", func(t *testing.T) {
		// @spec components/entity/user/delete "Code asked for before the removal"
		fan := newVerificationFan(t, users, "")
		v, err := repo.Create(ctx, fan.ID, fan.Email)
		require.NoError(t, err)

		require.NoError(t, users.Delete(ctx, fan.ID))

		_, err = repo.Get(ctx, v.ID)
		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func TestEmailVerificationRepository_CountAttempt(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	users := rdb.NewUserRepository(db, testAnnouncer)
	repo := rdb.NewEmailVerificationRepository(db, testAnnouncer)

	t.Run("up to five", func(t *testing.T) {
		// @spec components/entity/email-verification/count-attempt "First attempt"
		// @spec components/entity/email-verification/count-attempt "Sixth attempt"
		fan := newVerificationFan(t, users, "")
		_, err := repo.Create(ctx, fan.ID, fan.Email)
		require.NoError(t, err)

		for i := range entity.MaxEmailVerificationAttempts {
			v, err := repo.CountAttempt(ctx, fan.ID)
			require.NoError(t, err)
			assert.Equal(t, i+1, v.Attempts)
		}
		_, err = repo.CountAttempt(ctx, fan.ID)

		assert.ErrorIs(t, err, apperr.ErrResourceExhausted)
		v, err := repo.GetByUserID(ctx, fan.ID)
		require.NoError(t, err)
		assert.Equal(t, entity.MaxEmailVerificationAttempts, v.Attempts, "nothing added")
	})

	t.Run("ten at once", func(t *testing.T) {
		// @spec components/entity/email-verification/count-attempt "Ten attempts at once"
		fan := newVerificationFan(t, users, "")
		_, err := repo.Create(ctx, fan.ID, fan.Email)
		require.NoError(t, err)

		errs := make(chan error, 10)
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() {
				_, err := repo.CountAttempt(ctx, fan.ID)
				errs <- err
			})
		}
		wg.Wait()
		close(errs)

		var succeeded, refused int
		for err := range errs {
			if err == nil {
				succeeded++
				continue
			}
			assert.ErrorIs(t, err, apperr.ErrResourceExhausted)
			refused++
		}
		assert.Equal(t, 5, succeeded)
		assert.Equal(t, 5, refused)
	})

	t.Run("none in progress", func(t *testing.T) {
		// @spec components/entity/email-verification/count-attempt "None in progress"
		fan := newVerificationFan(t, users, "")

		_, err := repo.CountAttempt(ctx, fan.ID)

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func TestEmailVerificationRepository_Confirm(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	users := rdb.NewUserRepository(db, testAnnouncer)
	repo := rdb.NewEmailVerificationRepository(db, testAnnouncer)
	changesAnnounced := func(mark, userID string) []*entityv1.User {
		return usersAnnounced(t, db, mark, entity.SubjectUserEmailChanged, userID)
	}

	t.Run("own email", func(t *testing.T) {
		// @spec components/entity/email-verification/confirm "Own email confirmed"
		// @spec components/entity/email-verification/confirm "Confirmed twice"
		// @spec components/entity/email-verification/confirm "Own email"
		fan := newVerificationFan(t, users, "")
		v, err := repo.Create(ctx, fan.ID, fan.Email)
		require.NoError(t, err)
		mark := announcementMark(t, db)

		got, err := repo.Confirm(ctx, v.ID)

		require.NoError(t, err)
		assert.True(t, got.EmailVerified)
		assert.Equal(t, fan.Email, got.Email)
		_, err = repo.GetByUserID(ctx, fan.ID)
		assert.ErrorIs(t, err, apperr.ErrNotFound)
		_, err = repo.Confirm(ctx, v.ID)
		assert.ErrorIs(t, err, apperr.ErrNotFound)
		assert.Empty(t, changesAnnounced(mark, fan.ID))
	})

	t.Run("new address", func(t *testing.T) {
		// @spec components/entity/email-verification/confirm "New address confirmed"
		// @spec components/entity/email-verification/confirm "Changed from a verified email"
		fan := newVerificationFan(t, users, "")
		own, err := repo.Create(ctx, fan.ID, fan.Email)
		require.NoError(t, err)
		_, err = repo.Confirm(ctx, own.ID)
		require.NoError(t, err)
		changed := "changed-" + fan.Email
		v, err := repo.Create(ctx, fan.ID, changed)
		require.NoError(t, err)
		mark := announcementMark(t, db)

		got, err := repo.Confirm(ctx, v.ID)

		require.NoError(t, err)
		assert.Equal(t, changed, got.Email)
		assert.True(t, got.EmailVerified)
		announced := changesAnnounced(mark, fan.ID)
		require.Len(t, announced, 1)
		assert.Equal(t, fan.Email, announced[0].GetEmail().GetValue(), "the previous email")
		assert.True(t, announced[0].GetEmailVerified(), "the previous email was verified")
		assert.Empty(t, announced[0].GetName())
	})

	t.Run("taken meanwhile", func(t *testing.T) {
		// @spec components/entity/email-verification/confirm "Taken since the code was sent"
		fan := newVerificationFan(t, users, "")
		wanted := "wanted-" + fan.Email
		v, err := repo.Create(ctx, fan.ID, wanted)
		require.NoError(t, err)
		newVerificationFan(t, users, strings.ToUpper(wanted))
		mark := announcementMark(t, db)

		_, err = repo.Confirm(ctx, v.ID)

		assert.ErrorIs(t, err, apperr.ErrAlreadyExists)
		got, err := users.Get(ctx, fan.ID)
		require.NoError(t, err)
		assert.Equal(t, fan.Email, got.Email)
		assert.False(t, got.EmailVerified)
		assert.Empty(t, changesAnnounced(mark, fan.ID))
	})

	t.Run("announcement cannot be recorded", func(t *testing.T) {
		// @spec components/entity/email-verification/confirm "Announcement cannot be recorded"
		fan := newVerificationFan(t, users, "")
		failing := rdb.NewEmailVerificationRepository(db, failingAnnouncer{})
		v, err := failing.Create(ctx, fan.ID, "other-"+fan.Email)
		require.NoError(t, err)

		_, err = failing.Confirm(ctx, v.ID)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		got, err := users.Get(ctx, fan.ID)
		require.NoError(t, err)
		assert.Equal(t, fan.Email, got.Email)
		_, err = repo.Get(ctx, v.ID)
		assert.NoError(t, err, "the EmailVerification stays")
	})
}

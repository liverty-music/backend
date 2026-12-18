package rdb_test

import (
	"context"
	"testing"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
)

func emailCount(t *testing.T, db *rdb.Database) int {
	t.Helper()
	var n int
	require.NoError(t, db.Pool.QueryRow(context.Background(), `SELECT count(*) FROM emails`).Scan(&n))
	return n
}

func TestEmailRepository_Create(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// @spec components/entity/email/create "Stored"
	t.Run("stores one Email of the kind", func(t *testing.T) {
		t.Parallel()
		db := newTestDB(t)

		got, err := rdb.NewEmailRepository(db).Create(ctx, entity.EmailKindOrderConfirmation)

		require.NoError(t, err)
		assert.Equal(t, entity.EmailKindOrderConfirmation, got.Kind)
		assert.False(t, got.CreateTime.IsZero())
		assert.Equal(t, '7', rune(got.ID[14]), "a UUIDv7")
		var kind string
		require.NoError(t, db.Pool.QueryRow(ctx, `SELECT kind FROM emails WHERE id = $1`, got.ID).Scan(&kind))
		assert.Equal(t, "order_confirmation", kind)
		assert.Equal(t, 1, emailCount(t, db))
	})

	// @spec components/entity/email/create "No kind"
	t.Run("fails without a kind and stores nothing", func(t *testing.T) {
		t.Parallel()
		db := newTestDB(t)

		_, err := rdb.NewEmailRepository(db).Create(ctx, "")

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		assert.Zero(t, emailCount(t, db))
	})

	t.Run("fails with a kind no email has", func(t *testing.T) {
		t.Parallel()
		db := newTestDB(t)

		_, err := rdb.NewEmailRepository(db).Create(ctx, "newsletter")

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		assert.Zero(t, emailCount(t, db))
	})

	t.Run("two creates are two Emails", func(t *testing.T) {
		t.Parallel()
		db := newTestDB(t)
		repo := rdb.NewEmailRepository(db)

		a, err := repo.Create(ctx, entity.EmailKindPasskeyRegistrationLink)
		require.NoError(t, err)
		b, err := repo.Create(ctx, entity.EmailKindPasskeyRegistrationLink)
		require.NoError(t, err)

		assert.NotEqual(t, a.ID, b.ID)
		assert.Equal(t, 2, emailCount(t, db))
	})
}

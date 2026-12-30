package rdb_test

import (
	"context"
	"strings"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUserRepository_CreateDisplayName(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	repo := rdb.NewUserRepository(db, testAnnouncer)

	t.Run("with a display name", func(t *testing.T) {
		// @spec components/entity/user/create "Create with a display name"
		params := newUniqueUser()
		params.DisplayName = new("りん")

		user, err := repo.Create(ctx, params)

		require.NoError(t, err)
		assert.Equal(t, new("りん"), user.DisplayName)
		got, err := repo.Get(ctx, user.ID)
		require.NoError(t, err)
		assert.Equal(t, new("りん"), got.DisplayName)
	})

	t.Run("without a display name", func(t *testing.T) {
		// @spec components/entity/user/create "Create without a display name"
		// @spec components/entity/user "Never chosen"
		user, err := repo.Create(ctx, newUniqueUser())

		require.NoError(t, err)
		got, err := repo.Get(ctx, user.ID)
		require.NoError(t, err)
		assert.Nil(t, got.DisplayName)
	})

	t.Run("invalid display name", func(t *testing.T) {
		// @spec components/entity/user/create "Invalid display name"
		params := newUniqueUser()
		params.DisplayName = new(strings.Repeat("a", 21))

		_, err := repo.Create(ctx, params)

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		_, err = repo.GetByProviderUserID(ctx, params.ProviderUserID)
		assert.ErrorIs(t, err, apperr.ErrNotFound, "no User is stored")
	})

	t.Run("the longest names in code points are stored", func(t *testing.T) {
		params := newUniqueUser()
		params.DisplayName = new(strings.Repeat("🎸", 20))

		user, err := repo.Create(ctx, params)

		require.NoError(t, err)
		assert.Equal(t, params.DisplayName, user.DisplayName)
	})
}

func TestUserRepository_UpdateDisplayName(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	repo := rdb.NewUserRepository(db, testAnnouncer)

	newUser := func(t *testing.T, displayName *string) *entity.User {
		t.Helper()
		params := newUniqueUser()
		params.DisplayName = displayName
		u, err := repo.Create(ctx, params)
		require.NoError(t, err)
		u, err = repo.UpdatePersonalDetails(ctx, u.ID, new("山田 花子"), new("+819012345678"))
		require.NoError(t, err)
		return u
	}

	t.Run("first display name", func(t *testing.T) {
		// @spec components/entity/user/update-display-name "First display name"
		before := newUser(t, nil)

		updated, err := repo.UpdateDisplayName(ctx, before.ID, new("りん"))

		require.NoError(t, err)
		want := *before
		want.DisplayName = new("りん")
		assert.Equal(t, &want, updated, "every other attribute is unchanged")

		again, err := repo.UpdateDisplayName(ctx, before.ID, new("りん"))
		require.NoError(t, err, "repeating the same value succeeds")
		assert.Equal(t, updated, again)
	})

	t.Run("removed", func(t *testing.T) {
		// @spec components/entity/user/update-display-name "Removed"
		before := newUser(t, new("りん"))

		updated, err := repo.UpdateDisplayName(ctx, before.ID, nil)

		require.NoError(t, err)
		assert.Nil(t, updated.DisplayName)
		got, err := repo.Get(ctx, before.ID)
		require.NoError(t, err)
		assert.Nil(t, got.DisplayName)
	})

	t.Run("name another user has", func(t *testing.T) {
		// @spec components/entity/user/update-display-name "Name another User has"
		// @spec components/entity/user "Same name as another User"
		newUser(t, new("みく"))
		other := newUser(t, nil)

		updated, err := repo.UpdateDisplayName(ctx, other.ID, new("みく"))

		require.NoError(t, err)
		assert.Equal(t, new("みく"), updated.DisplayName)
	})

	t.Run("invalid display name", func(t *testing.T) {
		// @spec components/entity/user/update-display-name "Invalid display name"
		before := newUser(t, new("りん"))

		_, err := repo.UpdateDisplayName(ctx, before.ID, new(strings.Repeat("a", 21)))

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		got, err := repo.Get(ctx, before.ID)
		require.NoError(t, err)
		assert.Equal(t, new("りん"), got.DisplayName)
	})

	t.Run("unknown id", func(t *testing.T) {
		// @spec components/entity/user/update-display-name "Unknown id"
		_, err := repo.UpdateDisplayName(ctx, entity.NewID(), new("りん"))

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("empty id", func(t *testing.T) {
		_, err := repo.UpdateDisplayName(ctx, "", new("りん"))

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})
}

// @spec components/entity/user/delete "User with a display name"
func TestUserRepository_Delete_DisplayName(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	repo := rdb.NewUserRepository(db, testAnnouncer)
	const displayName = "りん-delete-marker"

	params := newUniqueUser()
	params.DisplayName = new(displayName)
	user, err := repo.Create(ctx, params)
	require.NoError(t, err)
	ticketID := seedIssuedTickets(t, db, seedAdmissionEvent(t, db), user.ID, 1)[0]
	require.NotEmpty(t, tablesHolding(t, db, displayName), "the search finds the name while the User exists")

	require.NoError(t, repo.Delete(ctx, user.ID))

	assert.True(t, rowExists(t, db, `SELECT 1 FROM tickets WHERE id = $1`, string(ticketID)), "ticket")
	assert.True(t, rowExists(t, db, `SELECT 1 FROM orders o JOIN tickets t ON t.order_id = o.id WHERE t.id = $1`, string(ticketID)), "order")
	assert.Empty(t, tablesHolding(t, db, displayName), "nothing stored contains the display name")
}

// tablesHolding returns the tables of the database with a row whose text holds
// s.
func tablesHolding(t *testing.T, db *rdb.Database, s string) []string {
	t.Helper()
	ctx := context.Background()
	rows, err := db.Pool.Query(ctx, `SELECT format('%I.%I', schemaname, tablename) FROM pg_tables
		WHERE schemaname NOT IN ('pg_catalog', 'information_schema')`)
	require.NoError(t, err)
	var tables []string
	for rows.Next() {
		var table string
		require.NoError(t, rows.Scan(&table))
		tables = append(tables, table)
	}
	require.NoError(t, rows.Err())

	var holding []string
	for _, table := range tables {
		var found bool
		require.NoError(t, db.Pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM `+table+` r WHERE strpos(r::text, $1) > 0)`, s).Scan(&found))
		if found {
			holding = append(holding, table)
		}
	}
	return holding
}

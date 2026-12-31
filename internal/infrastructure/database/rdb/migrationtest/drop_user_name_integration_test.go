package migrationtest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The last migration of OpenSpec change separate-display-name-from-legal-name:
// users.name is dropped only when no row holds a value in it.
func TestMigration_DropUserName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	conn, migrateTo := setupScratchDatabase(t, ctx, "20261230125517")

	_, err := conn.Exec(ctx, `INSERT INTO users (id, provider_user_id, name, email, preferred_language)
		VALUES ('019b0000-0000-7000-8000-000000000001', 'sub-1', 'a name', 'fan@example.com', 'ja')`)
	require.NoError(t, err)
	hasColumn := func() (found bool) {
		require.NoError(t, conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'app' AND table_name = 'users' AND column_name = 'name')`).Scan(&found))
		return found
	}

	err = <-startMigration(t, ctx, conn, "20261231041558")

	require.ErrorContains(t, err, "users.name holds a value")
	assert.True(t, hasColumn(), "a refused migration changes nothing")

	_, err = conn.Exec(ctx, `UPDATE users SET name = ''`)
	require.NoError(t, err)

	migrateTo("20261231041558")

	assert.False(t, hasColumn())
}

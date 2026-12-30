package migrationtest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The migration of OpenSpec change separate-display-name-from-legal-name, step
// 1: the previous release, which writes "name", and the next one, which does
// not, both create Users, and no User gets a display name from another value.
func TestMigration_AddUserDisplayName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	conn, migrateTo := setupScratchDatabase(t, ctx, "20261229203825")

	const previousInsert = `INSERT INTO users (id, provider_user_id, email, email_verified, name, preferred_language, time_zone)
		VALUES ($1, $2, $3, false, $4, 'ja', NULL)`
	_, err := conn.Exec(ctx, previousInsert, "019b0000-0000-7000-8000-000000000001", "sub-1", "fan1@example.com", "Fan")
	require.NoError(t, err)

	migrateTo("20261230055559")

	_, err = conn.Exec(ctx, previousInsert, "019b0000-0000-7000-8000-000000000002", "sub-2", "fan2@example.com", "")
	require.NoError(t, err, "the previous release still creates a User")

	_, err = conn.Exec(ctx, `INSERT INTO users (id, provider_user_id, email, email_verified, preferred_language, time_zone, display_name)
		VALUES ('019b0000-0000-7000-8000-000000000003', 'sub-3', 'fan3@example.com', false, 'ja', NULL, 'りん')`)
	require.NoError(t, err, "an insert without name succeeds")

	var withDisplayName int
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM users WHERE display_name IS NOT NULL`).Scan(&withDisplayName))
	assert.Equal(t, 1, withDisplayName, "only the User created with a display name has one")

	_, err = conn.Exec(ctx, `UPDATE users SET display_name = $1 WHERE provider_user_id = 'sub-1'`, "123456789012345678901")
	assert.ErrorContains(t, err, "chk_users_display_name_len")
}

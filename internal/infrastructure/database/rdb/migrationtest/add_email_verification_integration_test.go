package migrationtest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The migration of OpenSpec change require-verified-email-before-payment: every
// existing User starts unverified, and only the fan API may start the workflows
// it starts.
func TestMigration_AddEmailVerification(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	conn, migrateTo := setupScratchDatabase(t, ctx, "20261229042503")

	_, err := conn.Exec(ctx, `INSERT INTO users (id, provider_user_id, name, email, preferred_language)
		VALUES ('019b0000-0000-7000-8000-000000000001', 'sub-1', 'Fan', 'fan@example.com', 'ja')`)
	require.NoError(t, err)

	migrateTo("20261229144224")

	var verified bool
	require.NoError(t, conn.QueryRow(ctx, `SELECT email_verified FROM users WHERE provider_user_id = 'sub-1'`).Scan(&verified))
	assert.False(t, verified, "an existing User is not verified")

	for _, function := range []string{
		"app.start_send_email_verification(text, json, text, bigint, bigint, integer, text, jsonb)",
		"app.start_notify_email_change(text, json, text, bigint, bigint, integer, text, jsonb)",
	} {
		rows, err := conn.Query(ctx, `SELECT r.rolname FROM pg_roles r
			WHERE r.rolname IN ('fan_api', 'admin_console_api', 'organizer_console_api', 'workflow_worker', 'public')
			AND has_function_privilege(r.rolname, $1, 'EXECUTE')`, function)
		require.NoError(t, err)
		var roles []string
		for rows.Next() {
			var role string
			require.NoError(t, rows.Scan(&role))
			roles = append(roles, role)
		}
		require.NoError(t, rows.Err())
		assert.Equal(t, []string{"fan_api"}, roles, "who may execute %s", function)
	}
}

package testutil_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/testutil"
)

// TestNewDatabaseAt checks that a copy ends at the version it was asked for
// and that what one test writes to its copy reaches no other copy.
func TestNewDatabaseAt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	const version = "20250726101741"
	open := func() *pgx.Conn {
		conn, err := pgx.Connect(ctx, testutil.NewDatabaseAt(t, version).URL("app"))
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, conn.Close(context.Background())) })
		return conn
	}

	first := open()
	var applied int
	var last string
	require.NoError(t, first.QueryRow(ctx,
		`SELECT count(*), max(version) FROM atlas_schema_revisions WHERE version ~ '^[0-9]+$'`).Scan(&applied, &last))
	assert.Equal(t, 3, applied)
	assert.Equal(t, version, last)

	_, err := first.Exec(ctx, `CREATE TABLE only_in_the_first_copy (id INT)`)
	require.NoError(t, err)
	var leaked bool
	require.NoError(t, open().QueryRow(ctx, `SELECT to_regclass('app.only_in_the_first_copy') IS NOT NULL`).Scan(&leaked))
	assert.False(t, leaked)
}

// TestTemplateNames checks that a changed migration gives a new template to
// its own version and every later one, and leaves the earlier ones alone:
// a stale template would hide a broken migration from its test.
func TestTemplateNames(t *testing.T) {
	t.Parallel()

	files := []string{"1_a.sql", "2_b.sql", "3_c.sql"}
	names := func(t *testing.T, changed string) []string {
		t.Helper()
		dir := t.TempDir()
		for _, f := range files {
			content := "SELECT 1;"
			if f == changed {
				content = "SELECT 2;"
			}
			require.NoError(t, os.WriteFile(filepath.Join(dir, f), []byte(content), 0o600))
		}
		got, err := testutil.TemplateNames(dir, "3")
		require.NoError(t, err)
		require.Len(t, got, len(files))
		return got
	}

	original := names(t, "")
	assert.Equal(t, original, names(t, ""), "the same history has the same templates")

	changed := names(t, "2_b.sql")
	assert.Equal(t, original[0], changed[0])
	assert.NotEqual(t, original[1], changed[1])
	assert.NotEqual(t, original[2], changed[2])

	_, err := testutil.TemplateNames(t.TempDir(), "3")
	require.Error(t, err, "an empty directory")
}

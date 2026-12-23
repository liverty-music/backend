package migrationtest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// addURLDecidedByPrevious is the last migration before
	// 20261223014300_add_official_site_url_decided_by.sql.
	addURLDecidedByPrevious = "20261222080000"
	// addURLDecidedByVersion is
	// 20261223014300_add_official_site_url_decided_by.sql.
	addURLDecidedByVersion = "20261223014300"
)

// TestMigration_AddOfficialSiteURLDecidedBy checks that a site stored before
// the migration is decided by the catalog, so the refresh may still replace it.
func TestMigration_AddOfficialSiteURLDecidedBy(t *testing.T) {
	ctx := context.Background()
	conn, apply := setupScratchDatabase(t, ctx)
	apply(addURLDecidedByPrevious)
	_, err := conn.Exec(ctx, `INSERT INTO artists (id, name, mbid, listening_mbid) VALUES ($1, 'Artist', $2, $2)`, id(940), id(941))
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `INSERT INTO artist_official_site (id, artist_id, url) VALUES ($1, $2, 'https://example.com/')`, id(942), id(940))
	require.NoError(t, err)

	apply(addURLDecidedByVersion)

	var decidedBy string
	require.NoError(t, conn.QueryRow(ctx, `SELECT url_decided_by FROM artist_official_site WHERE id = $1`, id(942)).Scan(&decidedBy))
	assert.Equal(t, "catalog", decidedBy)
}

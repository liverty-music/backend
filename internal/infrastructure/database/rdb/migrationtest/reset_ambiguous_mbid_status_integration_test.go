package migrationtest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// resetAmbiguousMBIDStatusPrevious is the last migration before
	// 20261130025736_reset_ambiguous_mbid_status.sql.
	resetAmbiguousMBIDStatusPrevious = "20261130013759"
	// resetAmbiguousMBIDStatusVersion is
	// 20261130025736_reset_ambiguous_mbid_status.sql.
	resetAmbiguousMBIDStatusVersion = "20261130025736"
)

// TestMigration_ResetAmbiguousMBIDStatus loads artists in each MBID status,
// applies 20261130025736_reset_ambiguous_mbid_status.sql and checks that only
// the Ambiguous ones went back to Unverified, so the daily job decides them
// again and records their candidates; Verified and Unverified artists keep
// their status.
func TestMigration_ResetAmbiguousMBIDStatus(t *testing.T) {
	ctx := context.Background()
	conn, apply := setupScratchDatabase(t, ctx)
	apply(resetAmbiguousMBIDStatusPrevious)

	statuses := map[int]string{950: "ambiguous", 951: "ambiguous", 952: "verified", 953: "unverified"}
	for n, status := range statuses {
		_, err := conn.Exec(ctx, `INSERT INTO artists (id, name, mbid, listening_mbid, mbid_status) VALUES ($1, $2, $3, $3, $4)`,
			id(n), "Artist", id(n+100), status)
		require.NoError(t, err)
	}

	apply(resetAmbiguousMBIDStatusVersion)

	want := map[int]string{950: "unverified", 951: "unverified", 952: "verified", 953: "unverified"}
	for n, status := range want {
		var got string
		require.NoError(t, conn.QueryRow(ctx, `SELECT mbid_status FROM artists WHERE id = $1`, id(n)).Scan(&got))
		assert.Equal(t, status, got, "artist %d was %s", n, statuses[n])
	}
}

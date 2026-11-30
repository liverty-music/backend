package migrationtest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// recordMBIDCandidatesPrevious is the last migration before
	// 20261130013759_record_mbid_candidates.sql.
	recordMBIDCandidatesPrevious = "20261128230823"
	// recordMBIDCandidatesVersion is 20261130013759_record_mbid_candidates.sql.
	recordMBIDCandidatesVersion = "20261130013759"
)

// TestMigration_RecordMBIDCandidates loads artists in each MBID status, applies
// 20261130013759_record_mbid_candidates.sql and checks that the new column
// starts empty for every artist and that no status changes: resetting the
// Ambiguous artists is a later migration, after the code that records
// candidates is live.
func TestMigration_RecordMBIDCandidates(t *testing.T) {
	ctx := context.Background()
	conn, apply := setupScratchDatabase(t, ctx)
	apply(recordMBIDCandidatesPrevious)

	statuses := map[int]string{940: "ambiguous", 941: "verified", 942: "unverified"}
	for n, status := range statuses {
		_, err := conn.Exec(ctx, `INSERT INTO artists (id, name, mbid, listening_mbid, mbid_status) VALUES ($1, $2, $3, $3, $4)`,
			id(n), "Artist", id(n+100), status)
		require.NoError(t, err)
	}

	apply(recordMBIDCandidatesVersion)

	for n, status := range statuses {
		var got string
		var candidates *string
		require.NoError(t, conn.QueryRow(ctx, `SELECT mbid_status, mbid_candidates::text FROM artists WHERE id = $1`, id(n)).Scan(&got, &candidates))
		assert.Equal(t, status, got, "artist %d keeps its status", n)
		assert.Nil(t, candidates, "artist %d has no candidates yet", n)
	}
}

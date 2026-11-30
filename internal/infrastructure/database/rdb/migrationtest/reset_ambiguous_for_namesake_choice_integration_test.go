package migrationtest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// resetAmbiguousForNamesakeChoicePrevious is the last migration before
	// 20261130130033_reset_ambiguous_for_namesake_choice.sql.
	resetAmbiguousForNamesakeChoicePrevious = "20261130121331"
	// resetAmbiguousForNamesakeChoiceVersion is
	// 20261130130033_reset_ambiguous_for_namesake_choice.sql.
	resetAmbiguousForNamesakeChoiceVersion = "20261130130033"
)

// TestMigration_ResetAmbiguousForNamesakeChoice loads artists in each MBID
// status, the Ambiguous ones with recorded candidates, applies
// 20261130130033_reset_ambiguous_for_namesake_choice.sql and checks that only
// the Ambiguous ones went back to Unverified with their candidates cleared;
// the others keep their status.
func TestMigration_ResetAmbiguousForNamesakeChoice(t *testing.T) {
	ctx := context.Background()
	conn, apply := setupScratchDatabase(t, ctx)
	apply(resetAmbiguousForNamesakeChoicePrevious)

	statuses := map[int]string{970: "ambiguous", 971: "ambiguous", 972: "verified", 973: "unverified"}
	for n, status := range statuses {
		_, err := conn.Exec(ctx, `INSERT INTO artists (id, name, mbid, listening_mbid, mbid_status) VALUES ($1, 'Artist', $2, $2, $3)`,
			id(n), id(n+100), status)
		require.NoError(t, err)
	}
	for _, n := range []int{970, 971} {
		_, err := conn.Exec(ctx, `UPDATE artists SET mbid_candidates = $2 WHERE id = $1`, id(n), `[{"mbid":"`+id(n+200)+`","name":"Artist","activity_ended":false}]`)
		require.NoError(t, err)
	}

	apply(resetAmbiguousForNamesakeChoiceVersion)

	want := map[int]string{970: "unverified", 971: "unverified", 972: "verified", 973: "unverified"}
	for n, status := range want {
		var got string
		var candidates []byte
		require.NoError(t, conn.QueryRow(ctx, `SELECT mbid_status, mbid_candidates FROM artists WHERE id = $1`, id(n)).Scan(&got, &candidates))
		assert.Equal(t, status, got, "artist %d was %s", n, statuses[n])
		assert.Nil(t, candidates, "artist %d has no candidates", n)
	}
}

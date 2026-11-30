package migrationtest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// nullableArtistListeningMBIDPrevious is the last migration before
	// 20261130121331_nullable_artist_listening_mbid.sql.
	nullableArtistListeningMBIDPrevious = "20261130043150"
	// nullableArtistListeningMBIDVersion is
	// 20261130121331_nullable_artist_listening_mbid.sql.
	nullableArtistListeningMBIDVersion = "20261130121331"
)

// TestMigration_NullableArtistListeningMBID applies
// 20261130121331_nullable_artist_listening_mbid.sql to a database holding
// artists and checks that they keep their listening MBIDs, that an artist can
// then be stored without one (an artist a fan chose among namesakes), that
// several can, and that a listening MBID still names one artist.
func TestMigration_NullableArtistListeningMBID(t *testing.T) {
	ctx := context.Background()
	conn, apply := setupScratchDatabase(t, ctx)
	apply(nullableArtistListeningMBIDPrevious)

	_, err := conn.Exec(ctx, `INSERT INTO artists (id, name, mbid, listening_mbid, mbid_status) VALUES ($1, 'Lisa', $2, $2, 'verified')`, id(960), id(1060))
	require.NoError(t, err)

	apply(nullableArtistListeningMBIDVersion)

	var listening *string
	require.NoError(t, conn.QueryRow(ctx, `SELECT listening_mbid FROM artists WHERE id = $1`, id(960)).Scan(&listening))
	require.NotNil(t, listening)
	assert.Equal(t, id(1060), *listening)

	for n := 961; n <= 962; n++ {
		_, err := conn.Exec(ctx, `INSERT INTO artists (id, name, mbid, mbid_status) VALUES ($1, 'LiSA', $2, 'verified')`, id(n), id(n+100))
		require.NoError(t, err, "artist %d without a listening MBID", n)
	}

	_, err = conn.Exec(ctx, `INSERT INTO artists (id, name, mbid, listening_mbid) VALUES ($1, 'Lisa', $2, $3)`, id(963), id(1063), id(1060))
	assert.Error(t, err, "a listening MBID names one artist")
}

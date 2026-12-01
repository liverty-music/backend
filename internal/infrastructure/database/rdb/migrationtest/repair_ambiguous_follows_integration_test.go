package migrationtest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// repairAmbiguousFollowsPrevious is the last migration before
	// 20261201130000_repair_ambiguous_follows.sql.
	repairAmbiguousFollowsPrevious = "20261201120000"
	// repairAmbiguousFollowsVersion is 20261201130000_repair_ambiguous_follows.sql.
	repairAmbiguousFollowsVersion = "20261201130000"

	repairAdoID       = "019e3029-8044-761c-80f7-03302b865e72"
	repairAdoOldMBID  = "ca195d97-30d9-4870-8a52-7fd3c2e175c3"
	repairAdoNamesake = "e134b52f-2e9e-4734-9bc3-bea9648d1fa1"
	repairRedmanID    = "01a0147a-e70c-76bf-a5ce-0f0f8043aa89"
	repairRedmanMBID  = "1f1f6737-b930-46fc-8d25-110bb99f7490"
	repairCandidates  = `[{"mbid": "e134b52f-2e9e-4734-9bc3-bea9648d1fa1", "name": "Ado"}]`
)

// loadRepairArtists inserts the artists as they were read in production: Ado and Redman Ambiguous with
// candidates, fanart and an official site for Ado, plus one other Ambiguous artist the migration must not touch.
func loadRepairArtists(t *testing.T, ctx context.Context, conn *pgx.Conn) (other string) {
	t.Helper()
	other = id(970)
	for _, row := range []struct{ id, name, mbid string }{
		{repairAdoID, "Ado", repairAdoOldMBID},
		{repairRedmanID, "Redman", repairRedmanMBID},
		{other, "Lisa", id(971)},
	} {
		_, err := conn.Exec(ctx, `INSERT INTO artists (id, name, mbid, listening_mbid, mbid_status, mbid_candidates,
			fanart, fanart_sync_time, official_site_check_time)
			VALUES ($1, $2, $3, $3, 'ambiguous', $4::jsonb, '{"a": 1}'::jsonb, now(), now())`,
			row.id, row.name, row.mbid, repairCandidates)
		require.NoError(t, err)
	}
	_, err := conn.Exec(ctx, `INSERT INTO artist_official_site (id, artist_id, url) VALUES ($1, $2, 'https://old.example')`,
		id(972), repairAdoID)
	require.NoError(t, err)
	return other
}

type repairArtist struct {
	mbid, listening, status string
	candidates, fanart      *string
	fanartSync, siteCheck   *string
}

func readRepairArtist(t *testing.T, ctx context.Context, conn *pgx.Conn, artistID string) (a repairArtist) {
	t.Helper()
	require.NoError(t, conn.QueryRow(ctx, `SELECT mbid, listening_mbid, mbid_status, mbid_candidates::text, fanart::text,
		fanart_sync_time::text, official_site_check_time::text FROM artists WHERE id = $1`, artistID).
		Scan(&a.mbid, &a.listening, &a.status, &a.candidates, &a.fanart, &a.fanartSync, &a.siteCheck))
	return a
}

func officialSiteCount(t *testing.T, ctx context.Context, conn *pgx.Conn) (n int) {
	t.Helper()
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM artist_official_site WHERE artist_id = $1`, repairAdoID).Scan(&n))
	return n
}

// TestMigration_RepairAmbiguousFollows applies 20261201130000_repair_ambiguous_follows.sql to the artists as read
// in production and checks that Ado takes its namesake's MBID the way UpdateMBID replaces one, Redman only becomes
// Verified, and another Ambiguous artist is not touched.
func TestMigration_RepairAmbiguousFollows(t *testing.T) {
	ctx := context.Background()
	conn, apply := setupScratchDatabase(t, ctx)
	apply(repairAmbiguousFollowsPrevious)
	other := loadRepairArtists(t, ctx, conn)

	apply(repairAmbiguousFollowsVersion)

	ado := readRepairArtist(t, ctx, conn, repairAdoID)
	assert.Equal(t, repairAdoNamesake, ado.mbid)
	assert.Equal(t, repairAdoOldMBID, ado.listening, "the Last.fm page identity stays")
	assert.Equal(t, "verified", ado.status)
	assert.Nil(t, ado.candidates)
	assert.Nil(t, ado.fanart)
	assert.Nil(t, ado.fanartSync)
	assert.Nil(t, ado.siteCheck)
	assert.Zero(t, officialSiteCount(t, ctx, conn), "the official site of the replaced MBID is dropped")

	redman := readRepairArtist(t, ctx, conn, repairRedmanID)
	assert.Equal(t, repairRedmanMBID, redman.mbid)
	assert.Equal(t, "verified", redman.status)
	assert.Nil(t, redman.candidates)
	assert.NotNil(t, redman.fanart, "Redman keeps its MBID, so its fanart stays")

	untouched := readRepairArtist(t, ctx, conn, other)
	assert.Equal(t, "ambiguous", untouched.status)
	assert.NotNil(t, untouched.candidates)
}

// TestMigration_RepairAmbiguousFollowsLeavesChangedArtists checks that Ado is left alone when another artist has
// taken the namesake's MBID, and Redman when its MBID or status is no longer what was read.
func TestMigration_RepairAmbiguousFollowsLeavesChangedArtists(t *testing.T) {
	ctx := context.Background()
	conn, apply := setupScratchDatabase(t, ctx)
	apply(repairAmbiguousFollowsPrevious)
	loadRepairArtists(t, ctx, conn)
	_, err := conn.Exec(ctx, `INSERT INTO artists (id, name, mbid, listening_mbid) VALUES ($1, 'Ado', $2, $2)`, id(973), repairAdoNamesake)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `UPDATE artists SET mbid_status = 'verified' WHERE id = $1`, repairRedmanID)
	require.NoError(t, err)

	apply(repairAmbiguousFollowsVersion)

	ado := readRepairArtist(t, ctx, conn, repairAdoID)
	assert.Equal(t, repairAdoOldMBID, ado.mbid)
	assert.Equal(t, "ambiguous", ado.status)
	assert.NotNil(t, ado.candidates)
	assert.Equal(t, 1, officialSiteCount(t, ctx, conn), "its official site stays with its MBID")

	redman := readRepairArtist(t, ctx, conn, repairRedmanID)
	assert.Equal(t, "verified", redman.status)
	assert.NotNil(t, redman.candidates, "an artist no longer Ambiguous is not rewritten")
}

// TestMigration_RepairAmbiguousFollowsKeepsSiteOfCorrectedArtist checks that the official site is dropped only
// with the MBID the migration replaces: an Ado an admin already moved to the namesake keeps the site found for it.
func TestMigration_RepairAmbiguousFollowsKeepsSiteOfCorrectedArtist(t *testing.T) {
	ctx := context.Background()
	conn, apply := setupScratchDatabase(t, ctx)
	apply(repairAmbiguousFollowsPrevious)
	loadRepairArtists(t, ctx, conn)
	_, err := conn.Exec(ctx, `UPDATE artists SET mbid = $2, mbid_status = 'verified', mbid_candidates = NULL WHERE id = $1`,
		repairAdoID, repairAdoNamesake)
	require.NoError(t, err)

	apply(repairAmbiguousFollowsVersion)

	assert.Equal(t, 1, officialSiteCount(t, ctx, conn), "the site of an artist the migration did not change stays")
}

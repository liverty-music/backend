package migrationtest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// backfillArtistKnownNamesAliasesPrevious is the last migration before
	// 20261206050000_backfill_artist_known_names_aliases.sql.
	backfillArtistKnownNamesAliasesPrevious = "20261206040732"
	// backfillArtistKnownNamesAliasesVersion is
	// 20261206050000_backfill_artist_known_names_aliases.sql.
	backfillArtistKnownNamesAliasesVersion = "20261206050000"
)

// TestMigration_BackfillArtistKnownNamesAliases loads registered artists that
// know their name alone, and catalog aliases, applies
// 20261206050000_backfill_artist_known_names_aliases.sql and checks that an
// artist gets its catalog aliases once each, normalized, after the names it
// had, and that an artist the catalog has no alias for is left as it was.
func TestMigration_BackfillArtistKnownNamesAliases(t *testing.T) {
	ctx := context.Background()
	conn, apply := setupScratchDatabase(t, ctx)
	apply(backfillArtistKnownNamesAliasesPrevious)

	withAliases, withoutAliases := id(950), id(951)
	mbidWith, mbidWithout := id(953), id(954)
	_, err := conn.Exec(ctx, `INSERT INTO artists (id, name, mbid, listening_mbid, known_names) VALUES
		($1, 'Yorushika', $3, $3, '{yorushika}'),
		($2, 'Saucy Dog', $4, $4, '{"saucy dog"}')`, withAliases, withoutAliases, mbidWith, mbidWithout)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `INSERT INTO musicbrainz.artist_aliases (mbid, position, name, search_name, is_primary) VALUES
		($1, 0, 'ヨルシカ', 'よるしか', true),
		($1, 1, 'Ｙｏｒｕｓｈｉｋａ', 'yorushika', false),
		($1, 2, '  ヨルシカ ', 'よるしか', false)`, mbidWith)
	require.NoError(t, err)

	apply(backfillArtistKnownNamesAliasesVersion)

	read := func(artistID string) (known []string) {
		t.Helper()
		require.NoError(t, conn.QueryRow(ctx, `SELECT known_names FROM artists WHERE id = $1`, artistID).Scan(&known))
		return known
	}
	assert.Equal(t, []string{"yorushika", "ヨルシカ"}, read(withAliases))
	assert.Equal(t, []string{"saucy dog"}, read(withoutAliases))
}

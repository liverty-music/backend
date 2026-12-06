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
// know their name alone, and catalog names and aliases, applies
// 20261206050000_backfill_artist_known_names_aliases.sql and checks that an
// artist gets the catalog's name and aliases once each, normalized, after the
// names it had, and that an artist the catalog copy lacks is left as it was.
func TestMigration_BackfillArtistKnownNamesAliases(t *testing.T) {
	ctx := context.Background()
	conn, apply := setupScratchDatabase(t, ctx)
	apply(backfillArtistKnownNamesAliasesPrevious)

	withAliases, renamed, unlisted := id(950), id(951), id(952)
	mbidWith, mbidRenamed, mbidUnlisted := id(953), id(954), id(955)
	_, err := conn.Exec(ctx, `INSERT INTO artists (id, name, mbid, listening_mbid, known_names) VALUES
		($1, 'Yorushika', $4, $4, '{yorushika}'),
		($2, 'Saucy Dog', $5, $5, '{"saucy dog"}'),
		($3, 'Unlisted', $6, $6, '{unlisted}')`, withAliases, renamed, unlisted, mbidWith, mbidRenamed, mbidUnlisted)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `INSERT INTO musicbrainz.artists (mbid, name, search_name, activity_ended, has_knowledge_base_entry, fingerprint) VALUES
		($1, 'Yorushika', 'yorushika', false, true, '\x00'),
		($2, 'ＳＡＵＣＹ　ＤＯＧ (band)', 'saucy dog (band)', false, true, '\x01')`, mbidWith, mbidRenamed)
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
	assert.Equal(t, []string{"yorushika", "ヨルシカ"}, read(withAliases), "a name the artist knows, the catalog's name and each alias appear once")
	assert.Equal(t, []string{"saucy dog", "saucy dog (band)"}, read(renamed), "the catalog's name is added when the artist has no alias")
	assert.Equal(t, []string{"unlisted"}, read(unlisted), "an artist the catalog copy lacks is left as it was")
}

package rdb_test

import (
	"context"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	knownNamesMBIDA = "88888888-8888-4888-8888-00000000000a"
	knownNamesMBIDB = "88888888-8888-4888-8888-00000000000b"
	knownNamesMBIDC = "88888888-8888-4888-8888-00000000000c"
)

// createKnownAs registers an artist of the name under mbid with the aliases as
// its other known names, and returns it as registered.
func createKnownAs(t *testing.T, repo *rdb.ArtistRepository, name, mbid string, aliases ...string) *entity.Artist {
	t.Helper()
	artist := entity.NewArtist(name, mbid)
	artist.KnownNames = aliases
	created, err := repo.Create(context.Background(), artist)
	require.NoError(t, err)
	require.Len(t, created, 1)
	return created[0]
}

// knownNamesOf returns the known names stored for the artist.
func knownNamesOf(t *testing.T, repo *rdb.ArtistRepository, id string) []string {
	t.Helper()
	artist, err := repo.Get(context.Background(), id)
	require.NoError(t, err)
	return artist.KnownNames
}

func TestArtistRepository_UpdateKnownNames(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	// @spec components/entity/artist/update-known-names "Names replaced"
	t.Run("Names replaced", func(t *testing.T) {
		cleanTables(t, db)
		before := createKnownAs(t, repo, "ヨルシカ", knownNamesMBIDA, "Old Alias")
		announced := countAnnouncements(t, db)

		err := repo.UpdateKnownNames(ctx, before.ID, knownNamesMBIDA, []string{"ヨルシカ", "Yorushika"})

		require.NoError(t, err)
		after, err := repo.Get(ctx, before.ID)
		require.NoError(t, err)
		before.KnownNames = []string{"ヨルシカ", "yorushika"}
		assert.Equal(t, before, after, "nothing else changes")
		assert.Equal(t, announced, countAnnouncements(t, db))
	})

	// @spec components/entity/artist/update-known-names "Names of a replaced MBID"
	t.Run("Names of a replaced MBID", func(t *testing.T) {
		cleanTables(t, db)
		artist := createKnownAs(t, repo, "Penthouse", knownNamesMBIDA)
		require.NoError(t, repo.UpdateMBID(ctx, artist.ID, knownNamesMBIDB, "Penthouse", false, []string{"ペントハウス"}))

		err := repo.UpdateKnownNames(ctx, artist.ID, knownNamesMBIDA, []string{"namesake"})

		require.NoError(t, err)
		got, err := repo.Get(ctx, artist.ID)
		require.NoError(t, err)
		assert.Equal(t, []string{"penthouse", "ペントハウス"}, got.KnownNames)
	})

	// @spec components/entity/artist/update-known-names "Unknown artist"
	t.Run("Unknown artist", func(t *testing.T) {
		cleanTables(t, db)

		err := repo.UpdateKnownNames(ctx, entity.NewID(), knownNamesMBIDA, []string{"nobody"})

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func TestArtistRepository_Create_KnownNames(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)

	// @spec components/entity/artist/create "New artist with aliases"
	t.Run("New artist with aliases", func(t *testing.T) {
		cleanTables(t, db)
		// The name is not among the given known names: Create adds it.
		artist := createKnownAs(t, repo, "ヨルシカ", knownNamesMBIDA, "Yorushika")

		assert.ElementsMatch(t, []string{"ヨルシカ", "yorushika"}, knownNamesOf(t, repo, artist.ID))
	})

	// @spec components/entity/artist/create "New artist without aliases"
	t.Run("New artist without aliases", func(t *testing.T) {
		cleanTables(t, db)
		artist := createKnownAs(t, repo, "Ｓａｕｃｙ　Dog", knownNamesMBIDA)
		other := createKnownAs(t, repo, `Quote " and \ {brace}, comma`, knownNamesMBIDC, "NULL")

		assert.Equal(t, []string{"saucy dog"}, artist.KnownNames)
		assert.Equal(t, []string{`quote " and \ {brace}, comma`, "null"}, other.KnownNames)
		assert.Equal(t, other.KnownNames, knownNamesOf(t, repo, other.ID), "the names are stored as given")
	})

	// @spec components/entity/artist/create "Already registered"
	t.Run("Already registered", func(t *testing.T) {
		cleanTables(t, db)
		first := createKnownAs(t, repo, "ヨルシカ", knownNamesMBIDA, "Yorushika")

		again := createKnownAs(t, repo, "ヨルシカ", knownNamesMBIDA, "Other Alias")

		assert.Equal(t, first, again)
		assert.NotContains(t, knownNamesOf(t, repo, first.ID), "other alias")
	})
}

func TestArtistRepository_UpdateMBID_KnownNames(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	// @spec components/entity/artist/update-mbid "Corrected artist"
	t.Run("Corrected artist", func(t *testing.T) {
		cleanTables(t, db)
		artist := createKnownAs(t, repo, "Penthouse", knownNamesMBIDA, "UK Penthouse")

		err := repo.UpdateMBID(ctx, artist.ID, knownNamesMBIDB, "Penthouse", false, []string{"ペントハウス"})

		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"penthouse", "ペントハウス"}, knownNamesOf(t, repo, artist.ID),
			"the given names replace the earlier ones, with the stored name added")
	})

	t.Run("own MBID replaces the known names", func(t *testing.T) {
		cleanTables(t, db)
		artist := createKnownAs(t, repo, "ado", knownNamesMBIDA)

		require.NoError(t, repo.UpdateMBID(ctx, artist.ID, knownNamesMBIDA, "Ado", false, []string{"アド"}))

		got, err := repo.Get(ctx, artist.ID)
		require.NoError(t, err)
		assert.Equal(t, []string{"ado", "アド"}, got.KnownNames)
	})

	// @spec components/entity/artist/update-mbid "Refused change"
	t.Run("Refused change", func(t *testing.T) {
		cleanTables(t, db)
		artist := createKnownAs(t, repo, "Penthouse", knownNamesMBIDA, "UK Penthouse")
		createKnownAs(t, repo, "Other", knownNamesMBIDB)

		err := repo.UpdateMBID(ctx, artist.ID, knownNamesMBIDB, "Penthouse", false, []string{"ペントハウス"})

		require.ErrorIs(t, err, apperr.ErrAlreadyExists)
		got, err := repo.Get(ctx, artist.ID)
		require.NoError(t, err)
		assert.Equal(t, artist.KnownNames, got.KnownNames)
	})
}

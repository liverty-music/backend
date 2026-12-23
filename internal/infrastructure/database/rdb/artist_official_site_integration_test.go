package rdb_test

import (
	"context"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOfficialSiteUseCase_Create_Integration exercises the fix for
// liverty-music/backend#470: ArtistHandler.CreateOfficialSite used to build an
// entity.OfficialSite without an ID, so every insert failed. This test drives
// the real ID-minting path (usecase -> entity.NewOfficialSite -> real repo ->
// real Postgres) end to end, confirming a fresh id is stored and that a second
// site for the same artist is rejected as AlreadyExists.
func TestOfficialSiteUseCase_Create_Integration(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	uc := usecase.NewOfficialSiteUseCase(rdb.NewArtistRepository(db, testAnnouncer), rdb.NewTransactor(db))
	repo := rdb.NewArtistRepository(db, testAnnouncer)

	t.Run("stores a new official site with a fresh id for an artist without one", func(t *testing.T) {
		// @spec components/usecase/official-site/create "Artist without a site"
		cleanTables(t, db)
		artistID := seedArtist(t, db, "Site Artist", "aa000000-0000-0000-0000-00000ucsite1")

		err := uc.Create(ctx, artistID, "https://example.com")
		require.NoError(t, err)

		got, err := repo.GetOfficialSite(ctx, artistID)
		require.NoError(t, err)
		assert.NotEmpty(t, got.ID)
		assert.Equal(t, artistID, got.ArtistID)
		assert.Equal(t, "https://example.com", got.URL)
	})

	t.Run("a second official site for the same artist fails with AlreadyExists", func(t *testing.T) {
		// @spec components/usecase/official-site/create "Artist already has a site"
		cleanTables(t, db)
		artistID := seedArtist(t, db, "Site Artist Dup", "aa000000-0000-0000-0000-00000ucsite2")

		require.NoError(t, uc.Create(ctx, artistID, "https://first.example.com"))

		err := uc.Create(ctx, artistID, "https://second.example.com")

		assert.ErrorIs(t, err, apperr.ErrAlreadyExists)

		// The original site is kept, untouched by the failed second call.
		got, err := repo.GetOfficialSite(ctx, artistID)
		require.NoError(t, err)
		assert.Equal(t, "https://first.example.com", got.URL)
	})

	t.Run("an unknown artist id fails with FailedPrecondition", func(t *testing.T) {
		cleanTables(t, db)

		err := uc.Create(ctx, entity.NewID(), "https://example.com")

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	t.Run("successive calls mint different ids", func(t *testing.T) {
		cleanTables(t, db)
		artistA := seedArtist(t, db, "Artist A", "aa000000-0000-0000-0000-00000ucsite3")
		artistB := seedArtist(t, db, "Artist B", "aa000000-0000-0000-0000-00000ucsite4")

		require.NoError(t, uc.Create(ctx, artistA, "https://a.example.com"))
		require.NoError(t, uc.Create(ctx, artistB, "https://b.example.com"))

		siteA, err := repo.GetOfficialSite(ctx, artistA)
		require.NoError(t, err)
		siteB, err := repo.GetOfficialSite(ctx, artistB)
		require.NoError(t, err)

		assert.NotEqual(t, siteA.ID, siteB.ID)
	})
}

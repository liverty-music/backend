package rdb_test

import (
	"context"
	"sync"
	"testing"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
)

func TestSeriesImageRepository_ReplaceCover(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	repo := rdb.NewSeriesImageRepository(db, testAnnouncer)

	// newSeries returns a Series without a cover and two images, older first.
	newSeries := func(t *testing.T) (seriesID, older, newer string) {
		t.Helper()
		organizerID := seedOrganizer(t, db)
		seriesID = seedSeriesOnly(t, db, "Cover Tour")
		older, newer = entity.NewID(), entity.NewID()
		require.Less(t, older, newer)
		_, err := db.Pool.Exec(ctx, `INSERT INTO series_images (id, organizer_id) VALUES ($1, $3), ($2, $3)`, older, newer, organizerID)
		require.NoError(t, err)
		return seriesID, older, newer
	}
	cover := func(t *testing.T, seriesID string) string {
		t.Helper()
		var id string
		require.NoError(t, db.Pool.QueryRow(ctx, `SELECT series_image_id FROM series_cover_images WHERE series_id = $1`, seriesID).Scan(&id))
		return id
	}
	exists := func(t *testing.T, id string) bool {
		t.Helper()
		var found bool
		require.NoError(t, db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM series_images WHERE id = $1)`, id).Scan(&found))
		return found
	}

	// @spec components/entity/series-image/replace-cover "Replace a cover"
	// @spec components/entity/series-image/replace-cover "Repeated cut-over"
	t.Run("a newer image replaces the cover, once", func(t *testing.T) {
		seriesID, m1, m2 := newSeries(t)
		old, err := repo.ReplaceCover(ctx, seriesID, m1)
		require.NoError(t, err)
		assert.Empty(t, old, "the Series had no cover")

		old, err = repo.ReplaceCover(ctx, seriesID, m2)
		require.NoError(t, err)
		assert.Equal(t, m1, old)
		assert.Equal(t, m2, cover(t, seriesID))
		assert.False(t, exists(t, m1))

		old, err = repo.ReplaceCover(ctx, seriesID, m2)
		require.NoError(t, err)
		assert.Empty(t, old)
		assert.Equal(t, m2, cover(t, seriesID))
	})

	// @spec components/entity/series-image/replace-cover "Older image after a newer one"
	t.Run("an older image does not replace a newer cover", func(t *testing.T) {
		seriesID, m1, m2 := newSeries(t)
		_, err := repo.ReplaceCover(ctx, seriesID, m2)
		require.NoError(t, err)

		_, err = repo.ReplaceCover(ctx, seriesID, m1)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Equal(t, m2, cover(t, seriesID))
	})

	// @spec components/entity/series-image/replace-cover "Two images at the same time"
	t.Run("the newer of two at the same time is the cover", func(t *testing.T) {
		for range 20 {
			seriesID, m1, m2 := newSeries(t)
			var wg sync.WaitGroup
			var olderErr, newerErr error
			wg.Go(func() { _, olderErr = repo.ReplaceCover(ctx, seriesID, m1) })
			wg.Go(func() { _, newerErr = repo.ReplaceCover(ctx, seriesID, m2) })
			wg.Wait()

			require.NoError(t, newerErr)
			if olderErr != nil {
				require.ErrorIs(t, olderErr, apperr.ErrFailedPrecondition)
			}
			require.Equal(t, m2, cover(t, seriesID))
		}
	})

	// @spec components/entity/series-image/replace-cover "Series gone"
	t.Run("a Series that does not exist", func(t *testing.T) {
		_, m1, _ := newSeries(t)
		_, err := repo.ReplaceCover(ctx, entity.NewID(), m1)
		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

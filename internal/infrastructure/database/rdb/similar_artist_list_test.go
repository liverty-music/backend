package rdb_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
)

// similarCatalog fills the copy of the catalog with the test artists 1 to n,
// those in ended marked as ended, and the merged MBIDs: merged[from] = into.
func similarCatalog(t *testing.T, db *rdb.Database, n int, ended []int, merged map[int]int) {
	t.Helper()
	artists := make([]entity.MarketedCatalogArtist, 0, n)
	for i := 1; i <= n; i++ {
		if _, gone := merged[i]; gone {
			continue // the catalog holds no artist under a merged MBID
		}
		artist := catalogArtistOf(9000+i, fmt.Sprintf("Artist %d", i))
		for _, e := range ended {
			artist.ActivityEnded = artist.ActivityEnded || e == i
		}
		artists = append(artists, marketed(artist))
	}
	var redirects []entity.CatalogRedirect
	for from, into := range merged {
		redirects = append(redirects, entity.CatalogRedirect{MergedMBID: similarMBID(from), MBID: similarMBID(into)})
	}
	_, err := rdb.NewCatalogArtistRepository(db).Sync(context.Background(), "20261128-002205",
		[]entity.Market{catalogMarketJP}, artists, redirects, noChangeLimit)
	require.NoError(t, err)
}

// numbers returns from, from+1, ..., to.
func numbers(from, to int) []int {
	n := make([]int, 0, to-from+1)
	for i := from; i <= to; i++ {
		n = append(n, i)
	}
	return n
}

// similarMBIDs returns the MBIDs of the test artists of the numbers.
func similarMBIDs(n ...int) []string {
	return similar(0, n...).SimilarMBIDs
}

func TestSimilarArtistRepository_ListSimilar(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// setup returns a repository over a catalog of n artists and the given
	// lists.
	setup := func(t *testing.T, n int, ended []int, merged map[int]int, lists ...entity.SimilarArtists) *rdb.SimilarArtistRepository {
		t.Helper()
		db := newTestDB(t)
		similarCatalog(t, db, n, ended, merged)
		repo := rdb.NewSimilarArtistRepository(db)
		require.NoError(t, repo.ReplaceSimilar(ctx, "20261215-000003", 101313, lists))
		return repo
	}
	list := func(t *testing.T, repo *rdb.SimilarArtistRepository, seed *entity.Artist, limit int32) []*entity.Artist {
		t.Helper()
		artists, err := repo.ListSimilar(ctx, seed, limit)
		require.NoError(t, err)
		return artists
	}
	seedOf := func(n int) *entity.Artist { return entity.NewArtist("Seed", similarMBID(n)) }

	// @spec components/entity/artist/list-similar "Limit given"
	t.Run("Limit given", func(t *testing.T) {
		t.Parallel()
		repo := setup(t, 81, nil, nil, similar(1, numbers(2, 81)...))

		got := list(t, repo, seedOf(1), 10)

		assert.Equal(t, similarMBIDs(numbers(2, 11)...), mbidsOf(got))
		assert.Equal(t, "Artist 2", got[0].Name, "each artist has the name the catalog gives it")
	})

	// @spec components/entity/artist/list-similar "No limit"
	t.Run("No limit", func(t *testing.T) {
		t.Parallel()
		repo := setup(t, 81, []int{4}, nil, similar(1, numbers(2, 82)...))

		got := list(t, repo, seedOf(1), 0)

		assert.Equal(t, similarMBIDs(append([]int{2, 3}, numbers(5, 81)...)...), mbidsOf(got))
	})

	// @spec components/entity/artist/list-similar "Corrected artist"
	t.Run("Corrected artist", func(t *testing.T) {
		t.Parallel()
		repo := setup(t, 5, nil, nil, similar(1, 3), similar(2, 4, 5))
		corrected := seedOf(1)
		corrected.MBID = similarMBID(2)

		got := list(t, repo, corrected, 0)

		assert.Equal(t, similarMBIDs(4, 5), mbidsOf(got))
	})

	// @spec components/entity/artist/list-similar "Given artist merged in the catalog"
	t.Run("Given artist merged in the catalog", func(t *testing.T) {
		t.Parallel()
		repo := setup(t, 5, nil, map[int]int{1: 2}, similar(2, 3, 4))

		got := list(t, repo, seedOf(1), 0)

		assert.Equal(t, similarMBIDs(3, 4), mbidsOf(got))
	})

	// @spec components/entity/artist/list-similar "Merged artist with a list of its own"
	t.Run("Merged artist with a list of its own", func(t *testing.T) {
		t.Parallel()
		repo := setup(t, 6, nil, map[int]int{1: 2}, similar(1, 5, 6), similar(2, 3, 4))

		got := list(t, repo, seedOf(1), 0)

		assert.Equal(t, similarMBIDs(5, 6), mbidsOf(got))
	})

	// @spec components/entity/artist/list-similar "List stored under the merged MBID"
	t.Run("List stored under the merged MBID", func(t *testing.T) {
		t.Parallel()
		repo := setup(t, 5, nil, map[int]int{1: 2}, similar(1, 3, 4))

		got := list(t, repo, seedOf(2), 0)

		assert.Equal(t, similarMBIDs(3, 4), mbidsOf(got))
	})

	// @spec components/entity/artist/list-similar "Both have a list"
	t.Run("Both have a list", func(t *testing.T) {
		t.Parallel()
		repo := setup(t, 6, nil, map[int]int{1: 2}, similar(1, 3, 4, 5), similar(2, 6))

		got := list(t, repo, seedOf(2), 0)

		assert.Equal(t, similarMBIDs(6), mbidsOf(got))
	})

	// @spec components/entity/artist/list-similar "Several merged MBIDs with a list"
	t.Run("Several merged MBIDs with a list", func(t *testing.T) {
		t.Parallel()
		repo := setup(t, 83, nil, map[int]int{1: 3, 2: 3},
			similar(1, numbers(4, 23)...), similar(2, numbers(24, 83)...))

		got := list(t, repo, seedOf(3), 0)

		assert.Equal(t, similarMBIDs(numbers(24, 83)...), mbidsOf(got))
	})

	// @spec components/entity/artist/list-similar "Equally long lists under merged MBIDs"
	t.Run("Equally long lists under merged MBIDs", func(t *testing.T) {
		t.Parallel()
		db := newTestDB(t)
		similarCatalog(t, db, 5, nil, map[int]int{1: 3, 2: 3})
		repo := rdb.NewSimilarArtistRepository(db)
		require.NoError(t, repo.ReplaceSimilar(ctx, "20261215-000003", 101313,
			[]entity.SimilarArtists{similar(2, 5), similar(1, 4)}))
		// Store the smaller MBID's redirect last, as its list is, so that the
		// order the rows are read in cannot stand in for the tie rule.
		_, err := db.Pool.Exec(ctx, `UPDATE musicbrainz.artist_redirects SET mbid = mbid WHERE merged_mbid = $1`, similarMBID(1))
		require.NoError(t, err)

		got := list(t, repo, seedOf(3), 0)

		assert.Equal(t, similarMBIDs(4), mbidsOf(got))
	})

	// @spec components/entity/artist/list-similar "Artist without a list"
	t.Run("Artist without a list", func(t *testing.T) {
		t.Parallel()
		repo := setup(t, 3, nil, nil, similar(2, 3))

		got := list(t, repo, seedOf(1), 0)

		assert.Empty(t, got)
	})

	// @spec components/entity/artist/list-similar "Ended artist within the limit"
	t.Run("Ended artist within the limit", func(t *testing.T) {
		t.Parallel()
		repo := setup(t, 81, []int{4}, nil, similar(1, numbers(2, 81)...))

		got := list(t, repo, seedOf(1), 10)

		assert.Equal(t, similarMBIDs(append([]int{2, 3}, numbers(5, 12)...)...), mbidsOf(got))
	})

	// @spec components/entity/artist/list-similar "Given artist in its own list"
	t.Run("Given artist in its own list", func(t *testing.T) {
		t.Parallel()
		repo := setup(t, 4, nil, map[int]int{2: 1}, similar(1, 2, 3))

		got := list(t, repo, seedOf(1), 0)

		assert.Equal(t, similarMBIDs(3), mbidsOf(got))
	})

	// @spec components/entity/artist/list-similar "Artist gone from the catalog"
	t.Run("Artist gone from the catalog", func(t *testing.T) {
		t.Parallel()
		repo := setup(t, 3, nil, nil, similar(1, 2, 99, 3))

		got := list(t, repo, seedOf(1), 2)

		assert.Equal(t, similarMBIDs(2, 3), mbidsOf(got))
	})

	// @spec components/entity/artist/list-similar "Merged MBID"
	t.Run("Merged MBID", func(t *testing.T) {
		t.Parallel()
		repo := setup(t, 5, nil, map[int]int{2: 4}, similar(1, 2, 3, 4, 5))

		got := list(t, repo, seedOf(1), 0)

		assert.Equal(t, similarMBIDs(4, 3, 5), mbidsOf(got))
	})

	// @spec components/entity/artist/list-similar "No dump ever applied"
	t.Run("No dump ever applied", func(t *testing.T) {
		t.Parallel()
		db := newTestDB(t)
		similarCatalog(t, db, 3, nil, nil)

		_, err := rdb.NewSimilarArtistRepository(db).ListSimilar(ctx, seedOf(1), 0)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("the copy of the catalog was never filled", func(t *testing.T) {
		t.Parallel()
		db := newTestDB(t)
		repo := rdb.NewSimilarArtistRepository(db)
		require.NoError(t, repo.ReplaceSimilar(ctx, "20261215-000003", 101313, []entity.SimilarArtists{similar(1, 2)}))

		_, err := repo.ListSimilar(ctx, seedOf(1), 0)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}

// @spec components/entity/artist/list-similar "Store unreachable"
func TestSimilarArtistRepository_ListSimilar_StoreUnreachable(t *testing.T) {
	t.Parallel()
	repo, proxy := storeBehindProxy(t)

	proxy.Stop()

	for range 4 {
		_, err := repo.ListSimilar(context.Background(), entity.NewArtist("Seed", similarMBID(1)), 0)
		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	}
}

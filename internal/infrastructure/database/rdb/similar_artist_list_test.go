package rdb_test

import (
	"context"
	"encoding/json"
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

	// register stores the registered artist of the test artist n: found under
	// the listening MBID of n, with the MBID of mbid.
	register := func(t *testing.T, db *rdb.Database, name string, n, mbid int, status entity.MBIDStatus, ended bool) string {
		t.Helper()
		id := entity.NewID()
		_, err := db.Pool.Exec(ctx, `
			INSERT INTO artists (id, name, mbid, listening_mbid, mbid_status, activity_ended)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			id, name, similarMBID(mbid), similarMBID(n), status, ended)
		require.NoError(t, err)
		return id
	}
	// stored is setup that also returns the database, to register artists in.
	stored := func(t *testing.T, n int, ended []int, merged map[int]int, lists ...entity.SimilarArtists) (*rdb.Database, *rdb.SimilarArtistRepository) {
		t.Helper()
		db := newTestDB(t)
		similarCatalog(t, db, n, ended, merged)
		repo := rdb.NewSimilarArtistRepository(db)
		require.NoError(t, repo.ReplaceSimilar(ctx, "20261215-000003", 101313, lists))
		return db, repo
	}

	// @spec components/entity/artist/list-similar "Registered similar artist"
	t.Run("Registered similar artist", func(t *testing.T) {
		t.Parallel()
		db, repo := stored(t, 3, nil, nil, similar(1, 2, 3))
		id := register(t, db, "X", 2, 2, entity.MBIDStatusVerified, false)

		got := list(t, repo, seedOf(1), 0)

		require.Len(t, got, 2)
		assert.Equal(t, id, got[0].ID)
		assert.Equal(t, "X", got[0].Name, "the registered name, not the catalog's")
		assert.Equal(t, entity.MBIDStatusVerified, got[0].MBIDStatus)
	})

	// @spec components/entity/artist/list-similar "Unregistered similar artist"
	t.Run("Unregistered similar artist", func(t *testing.T) {
		t.Parallel()
		repo := setup(t, 2, nil, nil, similar(1, 2))

		got := list(t, repo, seedOf(1), 0)

		require.Len(t, got, 1)
		assert.Empty(t, got[0].ID)
		assert.Equal(t, "Artist 2", got[0].Name)
		assert.Equal(t, similarMBID(2), got[0].MBID)
		assert.Equal(t, similarMBID(2), got[0].LookupMBID())
		assert.False(t, got[0].IsOffered())
	})

	// @spec components/entity/artist/list-similar "Registered under a replaced MBID"
	t.Run("Registered under a replaced MBID", func(t *testing.T) {
		t.Parallel()
		db, repo := stored(t, 4, nil, nil, similar(1, 2, 3))
		id := register(t, db, "Corrected", 2, 4, entity.MBIDStatusVerified, false)

		got := list(t, repo, seedOf(1), 0)

		require.Len(t, got, 2)
		assert.Equal(t, id, got[0].ID)
		assert.Equal(t, similarMBID(4), got[0].MBID)
	})

	// @spec components/entity/artist/list-similar "Registered artist that has ended"
	t.Run("Registered artist that has ended", func(t *testing.T) {
		t.Parallel()
		db, repo := stored(t, 4, nil, nil, similar(1, 2, 3, 4))
		register(t, db, "Ended", 2, 2, entity.MBIDStatusVerified, true)

		got := list(t, repo, seedOf(1), 2)

		assert.Equal(t, similarMBIDs(3, 4), mbidsOf(got), "it does not count toward the limit")
	})

	// @spec components/entity/artist/list-similar "Registered artist the catalog does not know"
	t.Run("Registered artist the catalog does not know", func(t *testing.T) {
		t.Parallel()
		db, repo := stored(t, 3, nil, nil, similar(1, 99, 3))
		id := register(t, db, "Kept", 99, 99, entity.MBIDStatusVerified, false)

		got := list(t, repo, seedOf(1), 0)

		require.Len(t, got, 2)
		assert.Equal(t, id, got[0].ID)
	})

	// @spec components/entity/artist/list-similar "Two stored MBIDs of one registered artist"
	t.Run("Two stored MBIDs of one registered artist", func(t *testing.T) {
		t.Parallel()
		db, repo := stored(t, 4, nil, nil, similar(1, 2, 3, 4))
		id := register(t, db, "Corrected", 2, 4, entity.MBIDStatusVerified, false)

		got := list(t, repo, seedOf(1), 2)

		require.Len(t, got, 2, "it takes one place of the limit")
		assert.Equal(t, id, got[0].ID)
		assert.Equal(t, similarMBID(3), got[1].MBID)
	})

	// A merge the daily refresh has not moved the registered artist past yet.
	t.Run("a registered artist that still has a merged MBID is found", func(t *testing.T) {
		t.Parallel()
		db, repo := stored(t, 3, nil, map[int]int{2: 3}, similar(1, 2))
		id := register(t, db, "Not moved yet", 2, 2, entity.MBIDStatusVerified, false)

		got := list(t, repo, seedOf(1), 0)

		require.Len(t, got, 1)
		assert.Equal(t, id, got[0].ID)
	})

	t.Run("the given artist found under its listening MBID is left out", func(t *testing.T) {
		t.Parallel()
		// The seed was found under 4 and corrected to 1; the list of 1 holds 4.
		db, repo := stored(t, 4, nil, nil, similar(1, 4, 2))
		id := register(t, db, "Seed", 4, 1, entity.MBIDStatusVerified, false)
		seed := seedOf(1)
		seed.ID = id

		got := list(t, repo, seed, 0)

		assert.Equal(t, similarMBIDs(2), mbidsOf(got))
	})

	// The registry can hold the artist the given one was merged into as a row of
	// its own; both stand for the given artist.
	// @spec components/entity/artist/list-similar "Registered under the MBID the given artist was merged into"
	t.Run("a second row under the MBID the given artist was merged into is left out", func(t *testing.T) {
		t.Parallel()
		db, repo := stored(t, 3, nil, map[int]int{1: 2}, similar(1, 2, 3))
		given := register(t, db, "Given", 1, 1, entity.MBIDStatusVerified, false)
		register(t, db, "Merge survivor", 2, 2, entity.MBIDStatusVerified, false)
		seed := seedOf(1)
		seed.ID = given

		got := list(t, repo, seed, 0)

		assert.Equal(t, similarMBIDs(3), mbidsOf(got))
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

// The copy of the catalog is far larger than the database's memory, so the
// query must not look up a listed artist that is registered there. PostgreSQL
// folds a plain lateral subquery into a join and looks all of them up.
func TestSimilarArtistRepository_ListSimilar_ReadsTheCatalogOnlyForUnregisteredArtists(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := newTestDB(t)
	similarCatalog(t, db, 6, nil, nil)
	require.NoError(t, rdb.NewSimilarArtistRepository(db).ReplaceSimilar(ctx, "20261215-000003", 101313,
		[]entity.SimilarArtists{similar(1, 2, 3, 4, 5, 6)}))
	for _, n := range []int{2, 4, 6} {
		_, err := db.Pool.Exec(ctx, `INSERT INTO artists (id, name, mbid, listening_mbid) VALUES ($1, $2, $3, $3)`,
			entity.NewID(), fmt.Sprintf("Artist %d", n), similarMBID(n))
		require.NoError(t, err)
	}

	var plan []byte
	require.NoError(t, db.Pool.QueryRow(ctx,
		"EXPLAIN (ANALYZE, VERBOSE, FORMAT JSON) "+rdb.ListSimilarArtistsQuery,
		similarMBID(1), 0, entity.NewID(),
	).Scan(&plan))
	var explained []struct {
		Plan planNode
	}
	require.NoError(t, json.Unmarshal(plan, &explained))

	assert.Equal(t, 2.0, explained[0].Plan.loopsOf("musicbrainz", "artists"),
		"one lookup for each of the 2 unregistered artists, 3 and 5")
}

// planNode is a node of an EXPLAIN (FORMAT JSON) plan.
type planNode struct {
	Schema       string     `json:"Schema"`
	RelationName string     `json:"Relation Name"`
	ActualLoops  float64    `json:"Actual Loops"`
	Plans        []planNode `json:"Plans"`
}

// loopsOf returns how many times the plan read the table.
func (n planNode) loopsOf(schema, table string) float64 {
	var loops float64
	if n.Schema == schema && n.RelationName == table {
		loops = n.ActualLoops
	}
	for _, child := range n.Plans {
		loops += child.loopsOf(schema, table)
	}
	return loops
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

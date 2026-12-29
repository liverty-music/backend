package rdb_test

import (
	"context"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/testutil/dbproxy"
)

// similarMBID returns a well-formed MBID for the test artist n.
func similarMBID(n int) string { return catalogMBID(9000 + n) }

// similar is the list of artist a: the artists of the numbers.
func similar(a int, others ...int) entity.SimilarArtists {
	s := entity.SimilarArtists{MBID: similarMBID(a), SimilarMBIDs: []string{}}
	for _, o := range others {
		s.SimilarMBIDs = append(s.SimilarMBIDs, similarMBID(o))
	}
	return s
}

// storedLists reads every stored list as any reader sees it.
func storedLists(t *testing.T, db *rdb.Database) map[string][]string {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), `SELECT mbid::text, similar_mbids::text[] FROM artist_similar_mbids`)
	require.NoError(t, err)
	defer rows.Close()
	lists := map[string][]string{}
	for rows.Next() {
		var mbid string
		var others []string
		require.NoError(t, rows.Scan(&mbid, &others))
		lists[mbid] = others
	}
	require.NoError(t, rows.Err())
	return lists
}

// listsOf is the form storedLists returns.
func listsOf(lists ...entity.SimilarArtists) map[string][]string {
	m := map[string][]string{}
	for _, l := range lists {
		m[l.MBID] = l.SimilarMBIDs
	}
	return m
}

func TestSimilarArtistRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// setup returns a repository over a database that holds lists for the
	// artists 1 and 2, applied from the dump of 2026-12-15.
	setup := func(t *testing.T) (*rdb.Database, *rdb.SimilarArtistRepository) {
		t.Helper()
		db := newTestDB(t)
		repo := rdb.NewSimilarArtistRepository(db)
		require.NoError(t, repo.ReplaceSimilar(ctx, "20261215-000003", 101313,
			[]entity.SimilarArtists{similar(1, 3, 4), similar(2, 1)}))
		return db, repo
	}
	before := listsOf(similar(1, 3, 4), similar(2, 1))
	appliedBefore := &entity.AppliedListeningDump{ID: "20261215-000003", ListenerCount: 101313}

	assertUnchanged := func(t *testing.T, db *rdb.Database, repo *rdb.SimilarArtistRepository) {
		t.Helper()
		assert.Equal(t, before, storedLists(t, db))
		applied, err := repo.GetAppliedListeningDump(ctx)
		require.NoError(t, err)
		assert.Equal(t, appliedBefore, applied)
	}

	// @spec components/entity/artist/get-applied-listening-dump "Dump applied"
	t.Run("Dump applied", func(t *testing.T) {
		t.Parallel()
		_, repo := setup(t)

		applied, err := repo.GetAppliedListeningDump(ctx)

		require.NoError(t, err)
		assert.Equal(t, appliedBefore, applied)
	})

	// @spec components/entity/artist/get-applied-listening-dump "Never applied"
	t.Run("Never applied", func(t *testing.T) {
		t.Parallel()
		repo := rdb.NewSimilarArtistRepository(newTestDB(t))

		applied, err := repo.GetAppliedListeningDump(ctx)

		require.NoError(t, err)
		assert.Nil(t, applied)
	})

	// @spec components/entity/artist/replace-similar "New dump"
	t.Run("New dump", func(t *testing.T) {
		t.Parallel()
		db, repo := setup(t)

		err := repo.ReplaceSimilar(ctx, "20270101-000003", 102000,
			[]entity.SimilarArtists{similar(2, 3, 1), similar(3)})

		require.NoError(t, err)
		assert.Equal(t, listsOf(similar(2, 3, 1), similar(3)), storedLists(t, db))
		applied, err := repo.GetAppliedListeningDump(ctx)
		require.NoError(t, err)
		assert.Equal(t, &entity.AppliedListeningDump{ID: "20270101-000003", ListenerCount: 102000}, applied)
		assert.Zero(t, catalogRowCount(t, db, "artists"), "no artist is registered")
	})

	t.Run("the applied dump again", func(t *testing.T) {
		t.Parallel()
		db, repo := setup(t)

		require.NoError(t, repo.ReplaceSimilar(ctx, "20261215-000003", 101313, []entity.SimilarArtists{similar(5, 6)}))

		assert.Equal(t, listsOf(similar(5, 6)), storedLists(t, db))
	})

	// @spec components/entity/artist/replace-similar "Older dump than the applied one"
	t.Run("Older dump than the applied one", func(t *testing.T) {
		t.Parallel()
		db, repo := setup(t)

		err := repo.ReplaceSimilar(ctx, "20261115-000003", 90000, []entity.SimilarArtists{similar(5, 6)})

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assertUnchanged(t, db, repo)
	})

	// @spec components/entity/artist/replace-similar "Interrupted replacement"
	t.Run("Interrupted replacement", func(t *testing.T) {
		t.Parallel()
		db, repo := setup(t)

		// The second list cannot be copied in, after the earlier lists were
		// deleted.
		err := repo.ReplaceSimilar(ctx, "20270101-000003", 102000,
			[]entity.SimilarArtists{similar(5, 6), {MBID: "not-a-uuid"}})

		require.Error(t, err)
		assertUnchanged(t, db, repo)
	})

	// @spec components/entity/artist/replace-similar "Reader during the replacement"
	t.Run("Reader during the replacement", func(t *testing.T) {
		t.Parallel()
		db, repo := setup(t)
		similarCatalog(t, db, 6, nil, nil)
		// listed returns the artists similar to artist n as a reader gets them.
		// A reader the replacement blocked would run into the timeout.
		listed := func(n int) []string {
			t.Helper()
			readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			artists, err := repo.ListSimilar(readCtx, entity.NewArtist("Seed", similarMBID(n)), 0)
			require.NoError(t, err)
			return mbidsOf(artists)
		}

		// Hold the replacement between its writes and its commit: it records
		// the dump last, which this lock lets it wait for while readers go on.
		blocker, err := db.Pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = blocker.Rollback(ctx) }()
		_, err = blocker.Exec(ctx, `LOCK TABLE listening_dump_state IN EXCLUSIVE MODE`)
		require.NoError(t, err)

		done := make(chan error, 1)
		go func() {
			done <- repo.ReplaceSimilar(ctx, "20270101-000003", 102000, []entity.SimilarArtists{similar(5, 6)})
		}()
		testutil.Eventually(t, func() bool {
			return queryCount(t, db, `SELECT count(*) FROM pg_stat_activity
				WHERE datname = current_database() AND wait_event_type = 'Lock'`) == 1
		}, 10*time.Second, 10*time.Millisecond, "the replacement waits")

		assert.Equal(t, similarMBIDs(3, 4), listed(1), "the list from before")
		assert.Empty(t, listed(5), "the new list is not there yet")

		require.NoError(t, blocker.Rollback(ctx))
		require.NoError(t, <-done)
		assert.Empty(t, listed(1))
		assert.Equal(t, similarMBIDs(6), listed(5))
	})

	t.Run("two replacements do not interleave", func(t *testing.T) {
		t.Parallel()
		db := newTestDB(t)
		repo := rdb.NewSimilarArtistRepository(db)

		// Both start before any dump was applied; without a lock that covers
		// the empty state, the second copy would collide with the first.
		done := make(chan error, 2)
		for range 2 {
			go func() {
				done <- repo.ReplaceSimilar(ctx, "20261215-000003", 101313,
					[]entity.SimilarArtists{similar(1, 2), similar(2, 1)})
			}()
		}

		require.NoError(t, <-done)
		require.NoError(t, <-done)
		assert.Equal(t, listsOf(similar(1, 2), similar(2, 1)), storedLists(t, db))
	})
}

// storeBehindProxy returns the repository through a proxy that a test stops to
// make the store unreachable.
func storeBehindProxy(t *testing.T) (*rdb.SimilarArtistRepository, *dbproxy.Proxy) {
	t.Helper()
	clone := testutil.NewDatabase(t)
	proxy := dbproxy.Start(t, clone.Port)
	through := clone
	through.Port = proxy.Port()
	repo := rdb.NewSimilarArtistRepository(openTestDB(t, through, 2))
	_, err := repo.GetAppliedListeningDump(context.Background())
	require.NoError(t, err, "the store is reached through the proxy before it stops")
	return repo, proxy
}

// @spec components/entity/artist/get-applied-listening-dump "Store unreachable"
func TestSimilarArtistRepository_GetAppliedListeningDump_StoreUnreachable(t *testing.T) {
	t.Parallel()
	repo, proxy := storeBehindProxy(t)

	proxy.Stop()

	for range 4 {
		_, err := repo.GetAppliedListeningDump(context.Background())
		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	}
}

// @spec components/entity/artist/replace-similar "Store unreachable"
func TestSimilarArtistRepository_ReplaceSimilar_StoreUnreachable(t *testing.T) {
	t.Parallel()
	repo, proxy := storeBehindProxy(t)

	proxy.Stop()

	for range 4 {
		err := repo.ReplaceSimilar(context.Background(), "20261215-000003", 1, []entity.SimilarArtists{similar(1, 2)})
		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	}
}

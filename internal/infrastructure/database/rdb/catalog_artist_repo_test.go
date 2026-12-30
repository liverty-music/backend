package rdb_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"testing"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/testutil/dbproxy"
)

var (
	catalogMarketJP = entity.Market{Country: "JP", Language: "ja"}
	catalogMarketKR = entity.Market{Country: "KR", Language: "ko"}
)

// noChangeLimit is a limit of Sync that no dump reaches.
const noChangeLimit = math.MaxInt

// catalogMBID returns a well-formed MBID for the test artist n.
func catalogMBID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// marketed returns the artist with the markets it is relevant to.
func marketed(a *entity.CatalogArtist, markets ...entity.Market) entity.MarketedCatalogArtist {
	return entity.MarketedCatalogArtist{CatalogArtist: a, Markets: markets}
}

// catalogArtistOf returns the catalog artist n with the name.
func catalogArtistOf(n int, name string) *entity.CatalogArtist {
	return &entity.CatalogArtist{MBID: catalogMBID(n), Name: name}
}

// truncateCatalog empties the copy and its derived tables.
func truncateCatalog(t *testing.T, db *rdb.Database) {
	t.Helper()
	_, err := db.Pool.Exec(context.Background(), `
		TRUNCATE musicbrainz.artists, musicbrainz.artist_aliases, musicbrainz.artist_homepage_links,
		         musicbrainz.artist_redirects, musicbrainz.dump_state, artist_markets, artist_search_terms`)
	require.NoError(t, err)
}

// catalogRowCount counts the rows of the table (schema-qualified where needed).
func catalogRowCount(t *testing.T, db *rdb.Database, table string) int {
	t.Helper()
	var n int
	require.NoError(t, db.Pool.QueryRow(context.Background(), `SELECT count(*) FROM `+table).Scan(&n))
	return n
}

// artistNameInCopy returns the name the copy holds for the MBID.
func artistNameInCopy(t *testing.T, db *rdb.Database, mbid string) string {
	t.Helper()
	var name string
	require.NoError(t, db.Pool.QueryRow(context.Background(),
		`SELECT name FROM musicbrainz.artists WHERE mbid = $1`, mbid).Scan(&name))
	return name
}

// rowVersions returns the xmin of every row of the tables, by a key of the
// table and the row; a row nobody rewrote keeps its xmin.
func rowVersions(t *testing.T, db *rdb.Database) map[string]string {
	t.Helper()
	versions := map[string]string{}
	for _, q := range []struct{ table, key string }{
		{"musicbrainz.artists", "mbid"},
		{"musicbrainz.artist_aliases", "mbid || position"},
		{"musicbrainz.artist_homepage_links", "mbid || position"},
		{"musicbrainz.artist_redirects", "merged_mbid"},
		{"artist_markets", "mbid || market"},
		{"artist_search_terms", "mbid || term"},
	} {
		rows, err := db.Pool.Query(context.Background(), fmt.Sprintf(`SELECT %s, xmin::text FROM %s`, q.key, q.table))
		require.NoError(t, err)
		for rows.Next() {
			var k, x string
			require.NoError(t, rows.Scan(&k, &x))
			versions[q.table+"/"+k] = x
		}
		require.NoError(t, rows.Err())
		rows.Close()
	}
	return versions
}

func TestCatalogArtistRepository_GetAppliedDump(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewCatalogArtistRepository(db)
	ctx := context.Background()

	// @spec components/entity/catalog-artist/get-applied-dump "Copy never filled"
	t.Run("Copy never filled", func(t *testing.T) {
		truncateCatalog(t, db)

		got, err := repo.GetAppliedDump(ctx)

		require.NoError(t, err)
		assert.Nil(t, got)
	})

	// @spec components/entity/catalog-artist/get-applied-dump "Copy holds a dump"
	t.Run("Copy holds a dump", func(t *testing.T) {
		truncateCatalog(t, db)
		artists := []entity.MarketedCatalogArtist{
			marketed(catalogArtistOf(1, "ヨルシカ"), catalogMarketJP),
			marketed(catalogArtistOf(2, "LiSA"), catalogMarketJP),
			marketed(catalogArtistOf(3, "Noise Unit")),
		}
		_, err := repo.Sync(ctx, "20261128-002205", []entity.Market{catalogMarketJP, catalogMarketKR}, artists, nil, noChangeLimit)
		require.NoError(t, err)

		got, err := repo.GetAppliedDump(ctx)

		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, "20261128-002205", got.ID)
		assert.Equal(t, []entity.Market{catalogMarketJP, catalogMarketKR}, got.Markets)
		assert.EqualValues(t, 3, got.ArtistCount)
	})
}

// @spec components/entity/catalog-artist/get-applied-dump "Store unreachable"
func TestCatalogArtistRepository_GetAppliedDump_StoreUnreachable(t *testing.T) {
	t.Parallel()
	clone := testutil.NewDatabase(t)
	proxy := dbproxy.Start(t, clone.Port)
	through := clone
	through.Port = proxy.Port()
	repo := rdb.NewCatalogArtistRepository(openTestDB(t, through, 2))
	_, err := repo.GetAppliedDump(context.Background())
	require.NoError(t, err, "the store is reached through the proxy before it stops")

	proxy.Stop()

	for range 4 {
		_, err = repo.GetAppliedDump(context.Background())
		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	}
}

func TestCatalogArtistRepository_Sync(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewCatalogArtistRepository(db)
	ctx := context.Background()
	markets := []entity.Market{catalogMarketJP}

	// @spec components/entity/catalog-artist/sync "Name changed in the catalog"
	t.Run("Name changed in the catalog", func(t *testing.T) {
		truncateCatalog(t, db)
		_, err := repo.Sync(ctx, "20261128-002205", markets, []entity.MarketedCatalogArtist{marketed(catalogArtistOf(1, "the band"))}, nil, noChangeLimit)
		require.NoError(t, err)

		result, err := repo.Sync(ctx, "20261202-002233", markets, []entity.MarketedCatalogArtist{marketed(catalogArtistOf(1, "The Band"))}, nil, noChangeLimit)

		require.NoError(t, err)
		assert.Equal(t, entity.CatalogSyncResult{Changed: 1}, result)
		assert.Equal(t, "The Band", artistNameInCopy(t, db, catalogMBID(1)))
		applied, err := repo.GetAppliedDump(ctx)
		require.NoError(t, err)
		assert.Equal(t, "20261202-002233", applied.ID)
	})

	// firstImport is a dump of five artists whose last one violates the MBID
	// check, so a first import in chunks of two writes the first four and fails.
	firstImport := func(last *entity.CatalogArtist) []entity.MarketedCatalogArtist {
		out := make([]entity.MarketedCatalogArtist, 0, 5)
		for n := 1; n <= 4; n++ {
			out = append(out, marketed(catalogArtistOf(n, fmt.Sprintf("Artist %d", n))))
		}
		return append(out, marketed(last))
	}
	brokenLast := catalogArtistOf(5, "Artist 5")
	brokenLast.MBID = "too-short"

	// @spec components/entity/catalog-artist/sync "First import interrupted"
	t.Run("First import interrupted", func(t *testing.T) {
		truncateCatalog(t, db)
		chunked := rdb.NewCatalogArtistRepository(db)
		chunked.SetChunkSize(2)

		_, err := chunked.Sync(ctx, "20261202-002233", markets, firstImport(brokenLast), nil, noChangeLimit)

		require.Error(t, err)
		applied, err := chunked.GetAppliedDump(ctx)
		require.NoError(t, err)
		assert.Nil(t, applied, "no dump is recorded as applied")
		assert.Equal(t, 4, catalogRowCount(t, db, "musicbrainz.artists"), "the chunks that committed stay")
	})

	// @spec components/entity/catalog-artist/sync "First import resumed"
	t.Run("First import resumed", func(t *testing.T) {
		truncateCatalog(t, db)
		chunked := rdb.NewCatalogArtistRepository(db)
		chunked.SetChunkSize(2)
		_, err := chunked.Sync(ctx, "20261202-002233", markets, firstImport(brokenLast), nil, noChangeLimit)
		require.Error(t, err)

		result, err := chunked.Sync(ctx, "20261202-002233", markets, firstImport(catalogArtistOf(5, "Artist 5")), nil, noChangeLimit)

		require.NoError(t, err)
		assert.Equal(t, entity.CatalogSyncResult{Added: 1}, result, "only the artist the copy lacks is written")
		assert.Equal(t, 5, catalogRowCount(t, db, "musicbrainz.artists"))
		applied, err := chunked.GetAppliedDump(ctx)
		require.NoError(t, err)
		require.NotNil(t, applied)
		assert.Equal(t, "20261202-002233", applied.ID)
		assert.Equal(t, int64(5), applied.ArtistCount)
	})

	t.Run("Two first imports at once", func(t *testing.T) {
		truncateCatalog(t, db)
		dump := firstImport(catalogArtistOf(5, "Artist 5"))
		var wg sync.WaitGroup
		results := make([]entity.CatalogSyncResult, 2)
		errs := make([]error, 2)
		for i := range results {
			wg.Go(func() {
				chunked := rdb.NewCatalogArtistRepository(db)
				chunked.SetChunkSize(2)
				results[i], errs[i] = chunked.Sync(ctx, "20261202-002233", markets, dump, nil, noChangeLimit)
			})
		}
		wg.Wait()

		require.NoError(t, errs[0])
		require.NoError(t, errs[1])
		assert.Equal(t, 5, results[0].Added+results[1].Added, "the run that came second finds the copy filled and writes nothing")
		assert.Equal(t, 5, catalogRowCount(t, db, "musicbrainz.artists"))
	})

	// @spec components/entity/catalog-artist/sync "Older dump than the copy's"
	t.Run("An older dump is refused", func(t *testing.T) {
		truncateCatalog(t, db)
		_, err := repo.Sync(ctx, "20261202-002233", markets, []entity.MarketedCatalogArtist{marketed(catalogArtistOf(1, "Newer"))}, nil, noChangeLimit)
		require.NoError(t, err)

		_, err = repo.Sync(ctx, "20261128-002205", markets, []entity.MarketedCatalogArtist{marketed(catalogArtistOf(1, "Older"))}, nil, noChangeLimit)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Equal(t, "Newer", artistNameInCopy(t, db, catalogMBID(1)))
		applied, err := repo.GetAppliedDump(ctx)
		require.NoError(t, err)
		assert.Equal(t, "20261202-002233", applied.ID)
	})

	// limited has a copy of three artists and a dump that adds one, changes
	// one and removes one: 3 changes.
	limited := func(t *testing.T) []entity.MarketedCatalogArtist {
		t.Helper()
		truncateCatalog(t, db)
		_, err := repo.Sync(ctx, "20261128-002205", markets, []entity.MarketedCatalogArtist{
			marketed(catalogArtistOf(1, "Kept")), marketed(catalogArtistOf(2, "Before")), marketed(catalogArtistOf(3, "Gone")),
		}, nil, noChangeLimit)
		require.NoError(t, err)
		return []entity.MarketedCatalogArtist{
			marketed(catalogArtistOf(1, "Kept")), marketed(catalogArtistOf(2, "After")), marketed(catalogArtistOf(4, "New")),
		}
	}

	// @spec components/entity/catalog-artist/sync "More changes than the limit"
	t.Run("More changes than the limit", func(t *testing.T) {
		dump := limited(t)
		before := rowVersions(t, db)

		_, err := repo.Sync(ctx, "20261202-002233", markets, dump, nil, 2)

		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		appErr, ok := errors.AsType[*apperr.AppErr](err)
		require.True(t, ok)
		got := map[string]int64{}
		for _, a := range appErr.Attrs {
			if a.Value.Kind() == slog.KindInt64 {
				got[a.Key] = a.Value.Int64()
			}
		}
		assert.Equal(t, map[string]int64{"added": 1, "changed": 1, "removed": 1, "max_changes": 2}, got)
		assert.Equal(t, before, rowVersions(t, db), "nothing in the copy is written")
		applied, err := repo.GetAppliedDump(ctx)
		require.NoError(t, err)
		assert.Equal(t, "20261128-002205", applied.ID)
	})

	// @spec components/entity/catalog-artist/sync "As many changes as the limit"
	t.Run("As many changes as the limit", func(t *testing.T) {
		dump := limited(t)

		result, err := repo.Sync(ctx, "20261202-002233", markets, dump, nil, 3)

		require.NoError(t, err)
		assert.Equal(t, entity.CatalogSyncResult{Added: 1, Changed: 1, Removed: 1}, result)
		applied, err := repo.GetAppliedDump(ctx)
		require.NoError(t, err)
		assert.Equal(t, "20261202-002233", applied.ID)
	})

	// @spec components/entity/catalog-artist/sync "First import above the limit"
	t.Run("First import above the limit", func(t *testing.T) {
		truncateCatalog(t, db)

		result, err := repo.Sync(ctx, "20261202-002233", markets, firstImport(catalogArtistOf(5, "Artist 5")), nil, 2)

		require.NoError(t, err)
		assert.Equal(t, entity.CatalogSyncResult{Added: 5}, result)
		applied, err := repo.GetAppliedDump(ctx)
		require.NoError(t, err)
		require.NotNil(t, applied)
		assert.Equal(t, "20261202-002233", applied.ID)
	})

	// @spec components/entity/catalog-artist/sync "Artist gone from the catalog"
	t.Run("Artist gone from the catalog", func(t *testing.T) {
		truncateCatalog(t, db)
		gone := catalogArtistOf(1, "Gone")
		gone.Aliases = []entity.CatalogAlias{{Name: "Away"}}
		gone.OfficialSiteLinks = []entity.OfficialSiteRelation{{URL: "https://gone.example/"}}
		kept := catalogArtistOf(2, "Kept")
		_, err := repo.Sync(ctx, "20261128-002205", markets, []entity.MarketedCatalogArtist{marketed(gone, catalogMarketJP), marketed(kept)}, nil, noChangeLimit)
		require.NoError(t, err)
		registered := seedArtist(t, db, "Gone", catalogMBID(1))

		result, err := repo.Sync(ctx, "20261202-002233", markets, []entity.MarketedCatalogArtist{marketed(kept)}, nil, noChangeLimit)

		require.NoError(t, err)
		assert.Equal(t, entity.CatalogSyncResult{Removed: 1}, result)
		assert.Equal(t, 1, catalogRowCount(t, db, "musicbrainz.artists"))
		assert.Zero(t, catalogRowCount(t, db, "musicbrainz.artist_aliases"))
		assert.Zero(t, catalogRowCount(t, db, "musicbrainz.artist_homepage_links"))
		assert.Zero(t, catalogRowCount(t, db, "artist_markets"))
		assert.Zero(t, catalogRowCount(t, db, "artist_search_terms"))
		var mbid string
		require.NoError(t, db.Pool.QueryRow(ctx, `SELECT mbid FROM artists WHERE id = $1`, registered).Scan(&mbid))
		assert.Equal(t, catalogMBID(1), mbid, "the registered Artist is unchanged")
	})

	// @spec components/entity/catalog-artist/sync "Reader during Sync"
	t.Run("Reader during Sync", func(t *testing.T) {
		truncateCatalog(t, db)
		build := func(prefix string, n int) []entity.MarketedCatalogArtist {
			artists := make([]entity.MarketedCatalogArtist, n)
			for i := range artists {
				a := catalogArtistOf(i+1, fmt.Sprintf("%s %d", prefix, i))
				a.Aliases = []entity.CatalogAlias{{Name: fmt.Sprintf("%s alias %d", prefix, i)}}
				artists[i] = marketed(a, catalogMarketJP)
			}
			return artists
		}
		const before, after = 2000, 3000
		_, err := repo.Sync(ctx, "A", markets, build("old", before), nil, noChangeLimit)
		require.NoError(t, err)

		stop := make(chan struct{})
		var wg sync.WaitGroup
		var seen []string
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				// One statement reads one snapshot, so the dump id, the
				// artist count and the alias count come from one state.
				var dump string
				var artists, aliases int
				err := db.Pool.QueryRow(ctx, `
					SELECT (SELECT dump_id FROM musicbrainz.dump_state),
					       (SELECT count(*) FROM musicbrainz.artists),
					       (SELECT count(*) FROM musicbrainz.artist_aliases)`).Scan(&dump, &artists, &aliases)
				if err != nil {
					seen = append(seen, "error: "+err.Error())
					return
				}
				switch {
				case dump == "A" && artists == before && aliases == before:
					seen = append(seen, "A")
				case dump == "B" && artists == after && aliases == after:
					seen = append(seen, "B")
				default:
					seen = append(seen, fmt.Sprintf("mixed: %s %d %d", dump, artists, aliases))
					return
				}
			}
		})
		_, err = repo.Sync(ctx, "B", markets, build("new", after), nil, noChangeLimit)
		close(stop)
		wg.Wait()

		require.NoError(t, err)
		for _, s := range seen {
			assert.Contains(t, []string{"A", "B"}, s)
		}
	})

	// @spec components/entity/catalog-artist/sync "Interrupted Sync"
	t.Run("Interrupted Sync", func(t *testing.T) {
		truncateCatalog(t, db)
		_, err := repo.Sync(ctx, "20261128-002205", markets, []entity.MarketedCatalogArtist{marketed(catalogArtistOf(1, "Before"))}, nil, noChangeLimit)
		require.NoError(t, err)
		bad := catalogArtistOf(3, "Bad")
		bad.MBID = "too-short" // violates the MBID check, after the artists before it were copied

		_, err = repo.Sync(ctx, "20261202-002233", markets, []entity.MarketedCatalogArtist{
			marketed(catalogArtistOf(1, "After")), marketed(catalogArtistOf(2, "Two")), marketed(bad),
		}, nil, noChangeLimit)

		require.Error(t, err)
		assert.Equal(t, "Before", artistNameInCopy(t, db, catalogMBID(1)))
		assert.Equal(t, 1, catalogRowCount(t, db, "musicbrainz.artists"))
		applied, err := repo.GetAppliedDump(ctx)
		require.NoError(t, err)
		assert.Equal(t, "20261128-002205", applied.ID)
	})

	t.Run("A second Sync of the same dump writes no row", func(t *testing.T) {
		truncateCatalog(t, db)
		a := catalogArtistOf(1, "ヨルシカ")
		a.Aliases = []entity.CatalogAlias{{Name: "Yorushika", Locale: new("en"), Type: entity.CatalogAliasTypeArtistName, Primary: true}}
		a.OfficialSiteLinks = []entity.OfficialSiteRelation{{URL: "https://yorushika.example/", SourceCredit: "ヨルシカ"}}
		artists := []entity.MarketedCatalogArtist{marketed(a, catalogMarketJP), marketed(catalogArtistOf(2, "Other"))}
		redirects := []entity.CatalogRedirect{{MergedMBID: catalogMBID(9), MBID: catalogMBID(1)}}
		_, err := repo.Sync(ctx, "20261128-002205", markets, artists, redirects, noChangeLimit)
		require.NoError(t, err)
		first := rowVersions(t, db)
		require.NotEmpty(t, first)

		result, err := repo.Sync(ctx, "20261128-002205", markets, artists, redirects, noChangeLimit)

		require.NoError(t, err)
		assert.Equal(t, entity.CatalogSyncResult{}, result)
		assert.Equal(t, first, rowVersions(t, db))
	})

	t.Run("Aliases, links, markets and redirects follow the dump", func(t *testing.T) {
		truncateCatalog(t, db)
		a := catalogArtistOf(1, "ヨルシカ")
		a.Aliases = []entity.CatalogAlias{{Name: "Yorushika"}, {Name: "ヨルシカ"}}
		_, err := repo.Sync(ctx, "A", markets, []entity.MarketedCatalogArtist{marketed(a, catalogMarketJP)},
			[]entity.CatalogRedirect{{MergedMBID: catalogMBID(8), MBID: catalogMBID(1)}, {MergedMBID: catalogMBID(9), MBID: catalogMBID(1)}}, noChangeLimit)
		require.NoError(t, err)
		assert.Equal(t, 2, catalogRowCount(t, db, "musicbrainz.artist_aliases"))
		assert.Equal(t, 1, catalogRowCount(t, db, "artist_markets"))
		// The name, and each alias in the search form: ヨルシカ folds to
		// よるしか, yorushika is already folded.
		assert.Equal(t, 2, catalogRowCount(t, db, "artist_search_terms"))

		a.Aliases = []entity.CatalogAlias{{Name: "Yorushika"}}
		_, err = repo.Sync(ctx, "B", markets, []entity.MarketedCatalogArtist{marketed(a)},
			[]entity.CatalogRedirect{{MergedMBID: catalogMBID(8), MBID: catalogMBID(2)}}, noChangeLimit)
		require.NoError(t, err)

		assert.Equal(t, 1, catalogRowCount(t, db, "musicbrainz.artist_aliases"))
		assert.Zero(t, catalogRowCount(t, db, "artist_markets"), "no longer relevant to a market")
		assert.Zero(t, catalogRowCount(t, db, "artist_search_terms"))
		var target string
		require.NoError(t, db.Pool.QueryRow(ctx, `SELECT mbid FROM musicbrainz.artist_redirects WHERE merged_mbid = $1`, catalogMBID(8)).Scan(&target))
		assert.Equal(t, catalogMBID(2), target)
		assert.Equal(t, 1, catalogRowCount(t, db, "musicbrainz.artist_redirects"))
	})
}

// @spec components/entity/catalog-artist/sync "Store unreachable"
func TestCatalogArtistRepository_Sync_StoreUnreachable(t *testing.T) {
	t.Parallel()
	clone := testutil.NewDatabase(t)
	proxy := dbproxy.Start(t, clone.Port)
	through := clone
	through.Port = proxy.Port()
	db := openTestDB(t, through, 2)
	repo := rdb.NewCatalogArtistRepository(db)
	artists := []entity.MarketedCatalogArtist{marketed(catalogArtistOf(1, "One"))}
	markets := []entity.Market{catalogMarketJP}
	_, err := repo.Sync(context.Background(), "A", markets, artists, nil, noChangeLimit)
	require.NoError(t, err, "the store is reached through the proxy before it stops")

	proxy.Stop()

	for range 4 {
		_, err = repo.Sync(context.Background(), "B", markets, artists, nil, noChangeLimit)
		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	}
	assert.Equal(t, 1, catalogRowCount(t, openTestDB(t, clone, 2), "musicbrainz.artists"))
}

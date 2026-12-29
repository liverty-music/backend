package rdb_test

import (
	"context"
	"fmt"
	"sort"
	"testing"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/testutil/dbproxy"
)

const readTestDump = "20261202-002233"

// seedCatalog replaces the copy with a first import of the artists and
// redirects, through Sync, as the import job writes it.
func seedCatalog(t *testing.T, db *rdb.Database, artists []entity.MarketedCatalogArtist, redirects ...entity.CatalogRedirect) *rdb.CatalogArtistRepository {
	t.Helper()
	truncateCatalog(t, db)
	repo := rdb.NewCatalogArtistRepository(db)
	_, err := repo.Sync(context.Background(), readTestDump, []entity.Market{catalogMarketJP}, artists, redirects, noChangeLimit)
	require.NoError(t, err)
	return repo
}

// relevant is an artist relevant to Japan; plain is one relevant to no market.
func relevant(a *entity.CatalogArtist) entity.MarketedCatalogArtist {
	return marketed(a, catalogMarketJP)
}

func plain(a *entity.CatalogArtist) entity.MarketedCatalogArtist { return marketed(a) }

func withAliases(a *entity.CatalogArtist, aliases ...string) *entity.CatalogArtist {
	for _, name := range aliases {
		a.Aliases = append(a.Aliases, entity.CatalogAlias{Name: name, Type: entity.CatalogAliasTypeArtistName})
	}
	return a
}

func mbidsOf(artists []*entity.Artist) []string {
	out := make([]string, len(artists))
	for i, a := range artists {
		out[i] = a.MBID
	}
	return out
}

func catalogNamesOf(artists []*entity.Artist) []string {
	out := make([]string, len(artists))
	for i, a := range artists {
		out[i] = a.Name
	}
	return out
}

func TestCatalogArtistRepository_Search(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()

	// @spec components/entity/artist/search "Alias written in the other kana"
	t.Run("Alias written in the other kana", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{relevant(catalogArtistOf(1, "ヨルシカ"))})

		got, err := repo.Search(ctx, "よるしか")

		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "ヨルシカ", got[0].Name)
		assert.Equal(t, catalogMBID(1), got[0].MBID)
	})

	// @spec components/entity/artist/search "Alias in Latin letters"
	t.Run("Alias in Latin letters", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{
			relevant(withAliases(catalogArtistOf(1, "ヨルシカ"), "Yorushika")),
		})

		got, err := repo.Search(ctx, "Yorushika")

		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "ヨルシカ", got[0].Name, "returned under its catalog name")
		assert.Equal(t, []string{"ヨルシカ", "yorushika"}, got[0].KnownNames, "the search registers it, so it carries its catalog names")
	})

	// @spec components/entity/artist/search "Exact before prefix before partial"
	t.Run("Exact before prefix before partial", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{
			relevant(catalogArtistOf(1, "Mona Lisa Twins")),
			relevant(catalogArtistOf(2, "Lisa Loeb")),
			relevant(catalogArtistOf(3, "LiSA")),
		})

		got, err := repo.Search(ctx, "lisa")

		require.NoError(t, err)
		assert.Equal(t, []string{"LiSA", "Lisa Loeb", "Mona Lisa Twins"}, catalogNamesOf(got))
	})

	// @spec components/entity/artist/search "Name before alias"
	t.Run("Name before alias", func(t *testing.T) {
		// The artist matched only by an alias wins every later key (a
		// knowledge-base entry, a name that sorts first, the lower MBID), so
		// only the match by name can put LiSA first.
		byAlias := withAliases(catalogArtistOf(31, "Aaa"), "lisa")
		byAlias.HasKnowledgeBaseEntry = true
		lisa := catalogArtistOf(32, "LiSA")
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{relevant(byAlias), relevant(lisa)})

		got, err := repo.Search(ctx, "Lisa")

		require.NoError(t, err)
		assert.Equal(t, []string{"LiSA", "Aaa"}, catalogNamesOf(got))
	})

	// @spec components/entity/artist/search "From the market's country first"
	t.Run("From the market's country first", func(t *testing.T) {
		// The US singer wins every later key (a knowledge-base entry, a name
		// that sorts first in any collation, the lower MBID), so only her
		// country can put LiSA first.
		us, jp := "US", "JP"
		singer := withAliases(catalogArtistOf(21, "LISA"))
		singer.Country, singer.HasKnowledgeBaseEntry = &us, true
		lisa := catalogArtistOf(22, "LiSA")
		lisa.Country = &jp
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{relevant(singer), relevant(lisa)})

		got, err := repo.Search(ctx, "Lisa")

		require.NoError(t, err)
		assert.Equal(t, []string{"LiSA", "LISA"}, catalogNamesOf(got), "both relevant to Japan; LiSA is from Japan")
	})

	t.Run("A registered artist is not ranked first", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{
			relevant(catalogArtistOf(11, "Penthouse")),
			relevant(catalogArtistOf(12, "Penthouse")),
		})
		seedArtist(t, db, "Penthouse", catalogMBID(12))

		got, err := repo.Search(ctx, "Penthouse")

		require.NoError(t, err)
		assert.Equal(t, []string{catalogMBID(11), catalogMBID(12)}, mbidsOf(got), "by MBID once everything else ties")
	})

	// @spec components/entity/artist/search "Relevant to a market before the rest"
	t.Run("Relevant to a market before the rest", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{
			plain(catalogArtistOf(1, "Sid")),
			relevant(catalogArtistOf(2, "Sid")),
		})

		got, err := repo.Search(ctx, "Sid")

		require.NoError(t, err)
		assert.Equal(t, []string{catalogMBID(2), catalogMBID(1)}, mbidsOf(got))
	})

	// @spec components/entity/artist/search "Part of the name of an artist relevant to no market"
	t.Run("Part of the name of an artist relevant to no market", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{plain(catalogArtistOf(1, "Noise Unit"))})

		got, err := repo.Search(ctx, "oise")

		require.NoError(t, err)
		assert.NotNil(t, got)
		assert.Empty(t, got)
	})

	// @spec components/entity/artist/search "Full name of an artist relevant to no market"
	t.Run("Full name of an artist relevant to no market", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{plain(catalogArtistOf(1, "Noise Unit"))})

		got, err := repo.Search(ctx, "Noise Unit")

		require.NoError(t, err)
		assert.Equal(t, []string{"Noise Unit"}, catalogNamesOf(got))
	})

	t.Run("Part of the name of a registered artist's catalog entry", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{plain(catalogArtistOf(1, "Noise Unit"))})
		seedKnownArtist(t, db, "Noise Unit", catalogMBID(1), "Noise Unit")

		got, err := repo.Search(ctx, "oise")

		require.NoError(t, err)
		assert.Equal(t, []string{"Noise Unit"}, catalogNamesOf(got), "an artist a registered Artist holds is found by a part of its name")
	})

	t.Run("Part of an alias of a registered artist", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{plain(withAliases(catalogArtistOf(201, "Noise Unit"), "Hum Collective"))})
		seedKnownArtist(t, db, "Noise Unit", catalogMBID(201), "Noise Unit", "Hum Collective")

		got, err := repo.Search(ctx, "collect")

		require.NoError(t, err)
		assert.Equal(t, []string{"Noise Unit"}, catalogNamesOf(got), "the registered artist is known by the alias, so a part of it finds the artist")
	})

	t.Run("Part of a katakana name of a registered artist, written in hiragana", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{plain(catalogArtistOf(202, "ノイズユニット"))})
		seedKnownArtist(t, db, "ノイズユニット", catalogMBID(202), "ノイズユニット")

		got, err := repo.Search(ctx, "いずゆに")

		require.NoError(t, err)
		assert.Equal(t, []string{"ノイズユニット"}, catalogNamesOf(got), "the known name is folded like the search names")
	})

	t.Run("A part of a name nobody registered finds nothing", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{plain(catalogArtistOf(203, "Noise Unit"))})
		seedKnownArtist(t, db, "Other Band", catalogMBID(204), "Other Band")

		got, err := repo.Search(ctx, "oise")

		require.NoError(t, err)
		assert.Empty(t, got, "the registered artist is another one and Noise Unit is relevant to no market")
	})

	// @spec components/entity/artist/search "More than 25 matches"
	t.Run("More than 25 matches", func(t *testing.T) {
		var artists []entity.MarketedCatalogArtist
		var names []string
		// MBIDs apart from those of the registered artists of the other scenarios.
		for n := 1; n <= 40; n++ {
			name := fmt.Sprintf("Matching Band %02d", n)
			names = append(names, name)
			artists = append(artists, relevant(catalogArtistOf(100+n, name)))
		}
		repo := seedCatalog(t, db, artists)
		sort.Strings(names)

		got, err := repo.Search(ctx, "matching band")

		require.NoError(t, err)
		assert.Equal(t, names[:25], catalogNamesOf(got), "the first 25 in the order of the spec")
	})

	t.Run("Enough prefix matches of relevant artists leave the others out", func(t *testing.T) {
		// 25 prefix matches of artists relevant to Japan fill the answer, so
		// the exact match of an artist relevant to no market comes first and
		// the prefix matches of artists relevant to none are not reached.
		artists := []entity.MarketedCatalogArtist{plain(catalogArtistOf(201, "Zed"))}
		var relevantNames []string
		for n := 1; n <= 30; n++ {
			name := fmt.Sprintf("Zed Band %02d", n)
			relevantNames = append(relevantNames, name)
			artists = append(artists, relevant(catalogArtistOf(210+n, name)))
		}
		for n := 1; n <= 5; n++ {
			artists = append(artists, plain(catalogArtistOf(250+n, fmt.Sprintf("Zed Plain %02d", n))))
		}
		repo := seedCatalog(t, db, artists)
		sort.Strings(relevantNames)

		got, err := repo.Search(ctx, "zed")

		require.NoError(t, err)
		assert.Equal(t, append([]string{"Zed"}, relevantNames[:24]...), catalogNamesOf(got))
	})

	t.Run("Prefix matches of artists relevant to none come before partial matches", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{
			relevant(catalogArtistOf(301, "Big Yar")),
			plain(catalogArtistOf(302, "Yar Plain")),
			relevant(catalogArtistOf(303, "Yar Band")),
			relevant(withAliases(catalogArtistOf(304, "Other"), "Yar Alias")),
		})

		got, err := repo.Search(ctx, "yar")

		require.NoError(t, err)
		assert.Equal(t, []string{"Yar Band", "Yar Plain", "Other", "Big Yar"}, catalogNamesOf(got),
			"prefix by name (relevant, then the rest), prefix by alias only, then partial")
	})

	// @spec components/entity/artist/search "No match"
	t.Run("No match", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{relevant(catalogArtistOf(1, "LiSA"))})

		got, err := repo.Search(ctx, "zzzz nothing")

		require.NoError(t, err)
		assert.NotNil(t, got)
		assert.Empty(t, got)
	})

	t.Run("Query of white space and LIKE characters", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{relevant(catalogArtistOf(1, "100% Orange")), relevant(catalogArtistOf(2, "Other"))})

		blank, err := repo.Search(ctx, "   ")
		require.NoError(t, err)
		assert.Empty(t, blank, "white space matches nothing")

		got, err := repo.Search(ctx, "100%")
		require.NoError(t, err)
		assert.Equal(t, []string{"100% Orange"}, catalogNamesOf(got), "% is searched for, not read as a wildcard")
	})

	// @spec components/entity/artist/search "Copy never filled"
	t.Run("Copy never filled", func(t *testing.T) {
		truncateCatalog(t, db)

		_, err := rdb.NewCatalogArtistRepository(db).Search(ctx, "LiSA")

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	// @spec components/entity/catalog-artist/sync "Reader before the first import completes"
	t.Run("Reader before the first import completes", func(t *testing.T) {
		truncateCatalog(t, db)
		chunked := rdb.NewCatalogArtistRepository(db)
		chunked.SetChunkSize(2)
		broken := catalogArtistOf(5, "Artist 5")
		broken.MBID = "too-short"
		dump := []entity.MarketedCatalogArtist{
			relevant(catalogArtistOf(1, "LiSA")), relevant(catalogArtistOf(2, "LiSA Two")),
			relevant(catalogArtistOf(3, "LiSA Three")), relevant(catalogArtistOf(4, "LiSA Four")), relevant(broken),
		}
		_, err := chunked.Sync(ctx, readTestDump, []entity.Market{catalogMarketJP}, dump, nil, noChangeLimit)
		require.Error(t, err)
		require.Equal(t, 4, catalogRowCount(t, db, "musicbrainz.artists"), "the first import has written artists")

		_, err = chunked.Search(ctx, "LiSA")

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}

func TestCatalogArtistRepository_ListNamesakes(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()

	// @spec components/entity/artist/list-namesakes "Two artists share the name"
	t.Run("Two artists share the name", func(t *testing.T) {
		jp := catalogArtistOf(1, "Penthouse")
		country, disambiguation := "JP", "Japanese rock band"
		jp.Country, jp.Disambiguation, jp.Begin = &country, &disambiguation, entity.ParseActivityDate("1995-10")
		uk := catalogArtistOf(2, "Penthouse")
		ukCountry := "GB"
		uk.Country, uk.End, uk.ActivityEnded = &ukCountry, entity.ParseActivityDate("2001"), true
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{relevant(jp), plain(uk)})

		got, err := repo.ListNamesakes(ctx, "Penthouse")

		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, catalogMBID(1), got[0].MBID)
		require.NotNil(t, got[0].Country)
		assert.Equal(t, "JP", *got[0].Country)
		require.NotNil(t, got[0].Disambiguation)
		assert.Equal(t, "Japanese rock band", *got[0].Disambiguation)
		require.NotNil(t, got[0].Begin)
		assert.Equal(t, "1995-10", got[0].Begin.String())
		assert.Equal(t, catalogMBID(2), got[1].MBID)
		require.NotNil(t, got[1].End)
		assert.Equal(t, "2001", got[1].End.String())
		assert.True(t, got[1].ActivityEnded)
		assert.Nil(t, got[0].OfficialSiteURL)
	})

	// @spec components/entity/artist/list-namesakes "Different letter case"
	t.Run("Different letter case", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{relevant(catalogArtistOf(1, "Sumika"))})

		got, err := repo.ListNamesakes(ctx, "sumika")

		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "Sumika", got[0].Name)
	})

	// @spec components/entity/artist/list-namesakes "Similar name only"
	t.Run("Similar name only", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{
			relevant(catalogArtistOf(1, "Ado")), relevant(catalogArtistOf(2, "Adore")),
		})

		got, err := repo.ListNamesakes(ctx, "Ado")

		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "Ado", got[0].Name)
	})

	t.Run("Another kana is no namesake", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{relevant(catalogArtistOf(1, "ヨルシカ"))})

		got, err := repo.ListNamesakes(ctx, "よるしか")

		require.NoError(t, err)
		assert.Empty(t, got, "the spec folds letter case alone")
	})

	// @spec components/entity/artist/list-namesakes "No artist of that name"
	t.Run("No artist of that name", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{relevant(catalogArtistOf(1, "LiSA"))})

		got, err := repo.ListNamesakes(ctx, "Nobody")

		require.NoError(t, err)
		assert.NotNil(t, got)
		assert.Empty(t, got)
	})

	// @spec components/entity/artist/list-namesakes "Name recorded as an alias"
	t.Run("Name recorded as an alias", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{
			relevant(withAliases(catalogArtistOf(1, "シド"), "Sid")),
			plain(catalogArtistOf(2, "Sid")),
		})

		got, err := repo.ListNamesakes(ctx, "Sid")

		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, catalogMBID(2), got[0].MBID, "the artist named Sid comes before the one with the alias")
		assert.Equal(t, catalogMBID(1), got[1].MBID)
	})

	// @spec components/entity/artist/list-namesakes "Relevant namesake first"
	t.Run("Relevant namesake first", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{
			plain(catalogArtistOf(1, "Penthouse")), relevant(catalogArtistOf(2, "Penthouse")),
		})

		got, err := repo.ListNamesakes(ctx, "Penthouse")

		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, catalogMBID(2), got[0].MBID)
	})

	t.Run("Copy never filled", func(t *testing.T) {
		truncateCatalog(t, db)

		_, err := rdb.NewCatalogArtistRepository(db).ListNamesakes(ctx, "Penthouse")

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}

func TestCatalogArtistRepository_GetArtist(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()

	// @spec components/entity/artist/get-artist "Known MBID"
	t.Run("Known MBID", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{relevant(catalogArtistOf(1, "ヨルシカ"))})

		got, err := repo.GetArtist(ctx, catalogMBID(1))

		require.NoError(t, err)
		assert.Equal(t, "ヨルシカ", got.Name)
		assert.Equal(t, catalogMBID(1), got.MBID)
	})

	// @spec components/entity/artist/get-artist "Merged MBID"
	t.Run("Merged MBID", func(t *testing.T) {
		repo := seedCatalog(t, db,
			[]entity.MarketedCatalogArtist{relevant(catalogArtistOf(2, "B"))},
			entity.CatalogRedirect{MergedMBID: catalogMBID(1), MBID: catalogMBID(2)})

		got, err := repo.GetArtist(ctx, catalogMBID(1))

		require.NoError(t, err)
		assert.Equal(t, "B", got.Name)
		assert.Equal(t, catalogMBID(2), got.MBID, "the MBID of the artist it was merged into")
	})

	// @spec components/entity/artist/get-artist "Ended activity"
	t.Run("Ended activity", func(t *testing.T) {
		a := catalogArtistOf(1, "Gone Band")
		a.ActivityEnded, a.End = true, entity.ParseActivityDate("2016")
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{plain(a)})

		got, err := repo.GetArtist(ctx, catalogMBID(1))

		require.NoError(t, err)
		assert.True(t, got.ActivityEnded)
	})

	// @spec components/entity/artist/get-artist "Ended activity without an end date"
	t.Run("Ended activity without an end date", func(t *testing.T) {
		a := catalogArtistOf(1, "Gone Band")
		a.ActivityEnded = true
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{plain(a)})

		got, err := repo.GetArtist(ctx, catalogMBID(1))

		require.NoError(t, err)
		assert.True(t, got.ActivityEnded)
	})

	// @spec components/entity/artist/get-artist "Activity not ended"
	t.Run("Activity not ended", func(t *testing.T) {
		a := catalogArtistOf(1, "Active Band")
		a.Begin = entity.ParseActivityDate("2018-04")
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{plain(a)})

		got, err := repo.GetArtist(ctx, catalogMBID(1))

		require.NoError(t, err)
		assert.False(t, got.ActivityEnded)
	})

	// @spec components/entity/artist/get-artist "Unknown MBID"
	t.Run("Unknown MBID", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{relevant(catalogArtistOf(1, "ヨルシカ"))})

		_, err := repo.GetArtist(ctx, catalogMBID(99))

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	// @spec components/entity/artist/get-artist "Artist with aliases"
	t.Run("Artist with aliases", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{
			relevant(withAliases(catalogArtistOf(1, "ヨルシカ"), "Yorushika")),
		})

		got, err := repo.GetArtist(ctx, catalogMBID(1))

		require.NoError(t, err)
		assert.ElementsMatch(t, entity.NewKnownNames("ヨルシカ", "Yorushika"), got.KnownNames, "known by both names")
	})

	// @spec components/entity/artist/get-artist "Artist without aliases"
	t.Run("Artist without aliases", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{relevant(catalogArtistOf(1, "LiSA"))})

		got, err := repo.GetArtist(ctx, catalogMBID(1))

		require.NoError(t, err)
		assert.Equal(t, entity.NewKnownNames("LiSA"), got.KnownNames)
	})

	t.Run("Copy never filled", func(t *testing.T) {
		truncateCatalog(t, db)

		_, err := rdb.NewCatalogArtistRepository(db).GetArtist(ctx, catalogMBID(1))

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}

func TestCatalogArtistRepository_ListOfficialSiteRelations(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()

	t.Run("Links in the catalog's order", func(t *testing.T) {
		a := catalogArtistOf(1, "ヨルシカ")
		a.OfficialSiteLinks = []entity.OfficialSiteRelation{
			{URL: "https://yorushika.com/", SourceCredit: "n-buna"},
			{URL: "https://old.example.com/", Ended: true},
		}
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{relevant(a)})

		got, err := repo.ListOfficialSiteRelations(ctx, catalogMBID(1))

		require.NoError(t, err)
		assert.Equal(t, "ヨルシカ", got.ArtistName)
		assert.Equal(t, a.OfficialSiteLinks, got.Relations)
	})

	// @spec components/entity/artist/resolve-official-site-url "No homepage link"
	t.Run("No homepage link", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{relevant(catalogArtistOf(1, "ヨルシカ"))})

		got, err := repo.ListOfficialSiteRelations(ctx, catalogMBID(1))

		require.NoError(t, err)
		assert.Equal(t, "ヨルシカ", got.ArtistName)
		assert.Empty(t, got.Relations)
	})

	// @spec components/entity/artist/resolve-official-site-url "MBID unknown to the catalog"
	t.Run("MBID unknown to the catalog", func(t *testing.T) {
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{relevant(catalogArtistOf(1, "ヨルシカ"))})

		_, err := repo.ListOfficialSiteRelations(ctx, catalogMBID(99))

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	// @spec components/entity/artist/resolve-official-site-url "Merged MBID"
	t.Run("Merged MBID", func(t *testing.T) {
		b := catalogArtistOf(2, "B")
		b.OfficialSiteLinks = []entity.OfficialSiteRelation{{URL: "https://b.example.com/"}}
		repo := seedCatalog(t, db, []entity.MarketedCatalogArtist{relevant(b)},
			entity.CatalogRedirect{MergedMBID: catalogMBID(1), MBID: catalogMBID(2)})

		got, err := repo.ListOfficialSiteRelations(ctx, catalogMBID(1))

		require.NoError(t, err)
		assert.Equal(t, b.OfficialSiteLinks, got.Relations, "the links of the artist it was merged into")
	})

	t.Run("Copy never filled", func(t *testing.T) {
		truncateCatalog(t, db)

		_, err := rdb.NewCatalogArtistRepository(db).ListOfficialSiteRelations(ctx, catalogMBID(1))

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}

// The four readers fail with Unavailable when the store cannot be reached.
func TestCatalogArtistRepository_Read_StoreUnreachable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clone := testutil.NewDatabase(t)
	direct := openTestDB(t, clone, 2)
	seedCatalog(t, direct, []entity.MarketedCatalogArtist{relevant(catalogArtistOf(1, "LiSA"))})

	proxy := dbproxy.Start(t, clone.Port)
	through := clone
	through.Port = proxy.Port()
	repo := rdb.NewCatalogArtistRepository(openTestDB(t, through, 2))
	_, err := repo.Search(ctx, "LiSA")
	require.NoError(t, err, "the store is reached through the proxy before it stops")

	proxy.Stop()

	// The first calls use the connections the stop broke; later ones fail to
	// connect.
	for range 4 {
		// @spec components/entity/artist/search "Catalog unreachable"
		_, err = repo.Search(ctx, "LiSA")
		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		// @spec components/entity/artist/list-namesakes "Catalog unreachable"
		_, err = repo.ListNamesakes(ctx, "LiSA")
		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		// @spec components/entity/artist/get-artist "Catalog unreachable"
		_, err = repo.GetArtist(ctx, catalogMBID(1))
		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		// @spec components/entity/artist/resolve-official-site-url "Catalog unreachable"
		_, err = repo.ListOfficialSiteRelations(ctx, catalogMBID(1))
		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	}
}

// seedKnownArtist registers an artist the way Artist creation does: with the
// names it is known by (its name and the catalog's aliases), each normalized.
func seedKnownArtist(t *testing.T, db *rdb.Database, name, mbid string, knownNames ...string) {
	t.Helper()
	seedArtist(t, db, name, mbid)
	_, err := db.Pool.Exec(context.Background(),
		`UPDATE artists SET known_names = $1 WHERE mbid = $2`, entity.NewKnownNames(knownNames...), mbid)
	require.NoError(t, err)
}

package entity_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
)

func ptr[T any](v T) *T { return &v }

var (
	marketJapan = entity.Market{Country: "JP", Language: "ja"}
	marketKorea = entity.Market{Country: "KR", Language: "ko"}
)

func TestCatalogArtist_IsRelevantTo(t *testing.T) {
	t.Parallel()

	// @spec components/entity/catalog-artist "Active in the country"
	t.Run("active in the country", func(t *testing.T) {
		t.Parallel()
		a := &entity.CatalogArtist{Country: ptr("JP")}
		assert.True(t, a.IsRelevantTo(marketJapan))
	})

	// @spec components/entity/catalog-artist "Released in the country and well known"
	t.Run("released in the country and well known", func(t *testing.T) {
		t.Parallel()
		a := &entity.CatalogArtist{Country: ptr("US"), HasKnowledgeBaseEntry: true, ReleaseCountries: []string{"US", "JP"}}
		assert.True(t, a.IsRelevantTo(marketJapan))
	})

	// @spec components/entity/catalog-artist "Released in the country but not well known"
	t.Run("released in the country but not well known", func(t *testing.T) {
		t.Parallel()
		a := &entity.CatalogArtist{Country: ptr("US"), ReleaseCountries: []string{"JP"}}
		assert.False(t, a.IsRelevantTo(marketJapan))
	})

	// @spec components/entity/catalog-artist "Japanese name and well known"
	t.Run("japanese name and well known", func(t *testing.T) {
		t.Parallel()
		a := &entity.CatalogArtist{
			Country: ptr("KR"), HasKnowledgeBaseEntry: true, Name: "BTS",
			Aliases: []entity.CatalogAlias{{Name: "バンタン"}},
		}
		assert.True(t, a.IsRelevantTo(marketJapan))
	})

	t.Run("an alias with the language's locale is a name in the language", func(t *testing.T) {
		t.Parallel()
		a := &entity.CatalogArtist{
			Country: ptr("US"), HasKnowledgeBaseEntry: true, Name: "Band",
			Aliases: []entity.CatalogAlias{{Name: "Band", Locale: ptr("ja_JP")}},
		}
		assert.True(t, a.IsRelevantTo(marketJapan))
		assert.False(t, a.IsRelevantTo(marketKorea))
	})

	t.Run("kana and kanji count as a Japanese name only for Japanese", func(t *testing.T) {
		t.Parallel()
		a := &entity.CatalogArtist{Country: ptr("US"), HasKnowledgeBaseEntry: true, Name: "米津玄師"}
		assert.True(t, a.IsRelevantTo(marketJapan))
		assert.False(t, a.IsRelevantTo(marketKorea))
	})

	// @spec components/entity/catalog-artist "Worldwide release only"
	t.Run("worldwide release only", func(t *testing.T) {
		t.Parallel()
		// A worldwide (XW) release is no country's release, so it never
		// appears in ReleaseCountries; the artist has no other tie to Japan.
		a := &entity.CatalogArtist{Country: ptr("US"), HasKnowledgeBaseEntry: true, Name: "Band"}
		assert.False(t, a.IsRelevantTo(marketJapan))
	})

	// @spec components/entity/catalog-artist "Activity ended"
	t.Run("activity ended", func(t *testing.T) {
		t.Parallel()
		a := &entity.CatalogArtist{Country: ptr("JP"), ActivityEnded: true}
		assert.False(t, a.IsRelevantTo(marketJapan))
		assert.False(t, a.IsRelevantTo(marketKorea))
	})

	// @spec components/entity/catalog-artist "Another market"
	t.Run("another market", func(t *testing.T) {
		t.Parallel()
		a := &entity.CatalogArtist{Country: ptr("KR")}
		assert.True(t, a.IsRelevantTo(marketKorea))
		assert.False(t, a.IsRelevantTo(marketJapan))
	})
}

func TestParseMarkets(t *testing.T) {
	t.Parallel()

	got, err := entity.ParseMarkets("JP:ja, KR:ko")
	require.NoError(t, err)
	assert.Equal(t, []entity.Market{marketJapan, marketKorea}, got)
	assert.Equal(t, "JP:ja", got[0].String())

	for _, bad := range []string{"", "JP", "jp:ja", "JPN:ja", "JP:JA", "JP:ja,JP:ja", "JP:ja,"} {
		_, err := entity.ParseMarkets(bad)
		assert.Error(t, err, bad)
	}
}

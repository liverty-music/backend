package entity_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/liverty-music/backend/internal/entity"
)

func catalogArtistNamed(name string, aliases ...string) *entity.CatalogArtist {
	a := &entity.CatalogArtist{MBID: "00000000-0000-4000-8000-000000000001", Name: name}
	for _, alias := range aliases {
		a.Aliases = append(a.Aliases, entity.CatalogAlias{Name: alias})
	}
	return a
}

func TestCatalogArtist_NamesakeOf(t *testing.T) {
	t.Parallel()

	// @spec components/entity/catalog-artist "Name in another letter case"
	t.Run("name in another letter case", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, entity.NamesakeByName, catalogArtistNamed("Sumika").NamesakeOf("sumika"))
	})

	// @spec components/entity/catalog-artist "Name recorded only as an alias"
	t.Run("name recorded only as an alias", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, entity.NamesakeByAlias, catalogArtistNamed("シド", "Sid").NamesakeOf("Sid"))
	})

	t.Run("name and alias both equal it", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, entity.NamesakeByName, catalogArtistNamed("Sid", "SID").NamesakeOf("sid"))
	})

	// @spec components/entity/catalog-artist "Name that only resembles"
	t.Run("name that only resembles", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, entity.NotNamesake, catalogArtistNamed("Adore").NamesakeOf("Ado"))
	})

	// @spec components/entity/catalog-artist "The other kana"
	t.Run("the other kana", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, entity.NotNamesake, catalogArtistNamed("ヨルシカ").NamesakeOf("よるしか"))
	})

	t.Run("another width", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, entity.NotNamesake, catalogArtistNamed("ＳＩＤ").NamesakeOf("SID"))
	})
}

// @spec components/entity/catalog-artist "Namesakes by name first"
func TestOrderNamesakes(t *testing.T) {
	t.Parallel()
	byAlias := catalogArtistNamed("シド", "Sid")
	byName := catalogArtistNamed("Sid")
	other := catalogArtistNamed("Sidney")
	secondByName := catalogArtistNamed("SID")

	got := entity.OrderNamesakes("Sid", []*entity.CatalogArtist{byAlias, byName, other, secondByName})

	assert.Equal(t, []*entity.CatalogArtist{byName, secondByName, byAlias}, got,
		"namesakes by name first, each group in the given order, the others left out")
}

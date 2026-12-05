package entity_test

import (
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/stretchr/testify/assert"
)

func TestCatalogArtist_SetReleaseCountries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		codes []string
		want  []string
	}{
		// @spec components/entity/catalog-artist "Release in Japan"
		{name: "Release in Japan", codes: []string{"KR", "JP", "JP"}, want: []string{"JP", "KR"}},
		// @spec components/entity/catalog-artist "Worldwide release only"
		{name: "Worldwide release only", codes: []string{entity.WorldwideReleaseCountry}, want: nil},
		// @spec components/entity/catalog-artist "Worldwide release beside a country"
		{name: "Worldwide release beside a country", codes: []string{entity.WorldwideReleaseCountry, "JP"}, want: []string{"JP"}},
		{name: "a release with no country adds none", codes: []string{"", "US"}, want: []string{"US"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			a := &entity.CatalogArtist{ReleaseCountries: []string{"GB"}}
			a.SetReleaseCountries(tt.codes)
			assert.Equal(t, tt.want, a.ReleaseCountries)
		})
	}
}

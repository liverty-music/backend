package entity_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/liverty-music/backend/internal/entity"
)

func subdivision(code string) *entity.Area {
	return &entity.Area{Code: code, Kind: entity.AreaKindSubdivision, CountryCode: code[:2], NameEN: code}
}

func TestArea_IsFirstLevel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		area *entity.Area
		want bool
	}{
		// @spec components/entity/area "Prefecture"
		{name: "Prefecture", area: subdivision("JP-13"), want: true},
		// @spec components/entity/area "Territory without subdivisions"
		{name: "Territory without subdivisions", area: &entity.Area{Code: "HK", Kind: entity.AreaKindCountry, CountryCode: "HK", NameEN: "Hong Kong"}, want: true},
		// @spec components/entity/area "Lower-level subdivision"
		{name: "Lower-level subdivision", area: &entity.Area{Code: "FR-33", Kind: entity.AreaKindSubdivision, CountryCode: "FR", ParentCode: new("FR-NAQ"), NameEN: "Gironde"}, want: false},
		// @spec components/entity/area "Withdrawn code"
		{name: "Withdrawn code", area: &entity.Area{Code: "FR-75", Kind: entity.AreaKindSubdivision, CountryCode: "FR", ReplacedByCode: new("FR-IDF"), NameEN: "Paris"}, want: false},
		// @spec components/entity/area "Region"
		{name: "Region", area: &entity.Area{Code: "JP-KANTO", Kind: entity.AreaKindRegion, CountryCode: "JP", NameEN: "Kanto"}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.area.IsFirstLevel())
		})
	}
}

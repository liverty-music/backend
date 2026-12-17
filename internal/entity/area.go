package entity

import "context"

// AreaKind is what an Area stands for.
type AreaKind string

const (
	// AreaKindSubdivision is a subdivision from the ISO 3166-2 list (JP-13).
	AreaKindSubdivision AreaKind = "subdivision"
	// AreaKindCountry is a country or territory with no subdivision of its
	// own, named by its ISO 3166-1 code (HK).
	AreaKindCountry AreaKind = "country"
	// AreaKindRegion groups first-level Areas of one country (JP-KANTO).
	AreaKindRegion AreaKind = "region"
)

// ReferencePointSource says how an Area's reference point was obtained.
type ReferencePointSource string

const (
	// ReferencePointLegacy is the former prefecture table.
	ReferencePointLegacy ReferencePointSource = "legacy_prefecture_table"
	// ReferencePointLabel is a published map dataset's label point for the Area.
	ReferencePointLabel ReferencePointSource = "natural_earth_label"
	// ReferencePointChildren is the mean of the label points of the Area's
	// lower-level Areas.
	ReferencePointChildren ReferencePointSource = "natural_earth_children"
	// ReferencePointManual is set by hand.
	ReferencePointManual ReferencePointSource = "manual"
)

// Area is a named part of the world that Venues, Homes and reference areas
// name by its code: a subdivision, a country or territory without
// subdivisions, or a region grouping first-level Areas of a country. Areas
// are reference data generated from published releases; no operation
// creates one. The constraints of the areas and area_memberships tables hold
// the rules of its code, region, time zone and reference point.
//
// Corresponds to liverty_music.entity.v1.Area.
type Area struct {
	// Code is the Area's identity: JP-13, HK or JP-KANTO.
	Code string
	// Kind is what the Area stands for.
	Kind AreaKind
	// CountryCode is the ISO 3166-1 alpha-2 code of the Area's country, the
	// first two letters of Code.
	CountryCode string
	// ParentCode is the subdivision a lower-level subdivision lies in; nil
	// for a first-level subdivision, a country and a region.
	ParentCode *string
	// ReplacedByCode is the Area that took over a withdrawn code; nil while
	// the code is current.
	ReplacedByCode *string
	// NameEN is the English name.
	NameEN string
	// NameJA is the Japanese name; nil when the published data has none.
	NameJA *string
	// ReferencePoint is where NEARBY distances are measured from; nil when
	// none is known.
	ReferencePoint *Coordinates
	// ReferencePointSource says how ReferencePoint was obtained; set exactly
	// when ReferencePoint is.
	ReferencePointSource *ReferencePointSource
	// TimeZone is the IANA zone of the whole Area; nil when the Area spans
	// zones or none is known.
	TimeZone *string
	// RegionCodes are the regions that group this first-level Area.
	RegionCodes []string
}

// IsFirstLevel reports whether the Area can be a Venue's admin area or a
// Home: it is not a region and has neither a parent nor a replacement.
func (a *Area) IsFirstLevel() bool {
	return a.Kind != AreaKindRegion && a.ParentCode == nil && a.ReplacedByCode == nil
}

// AreaTimeZone is a time zone some part of a country lies in, with the
// names a screen shows for it.
//
// Corresponds to liverty_music.entity.v1.TimeZoneOption.
type AreaTimeZone struct {
	// Name is the IANA name: Asia/Seoul.
	Name string
	// NameEN is the English name, the zone's exemplar city (Seoul), except
	// Japan for Asia/Tokyo.
	NameEN string
	// NameJA is the Japanese name (ソウル, 日本 for Asia/Tokyo); nil when
	// the published data has none.
	NameJA *string
}

// Country is a country or territory that has first-level Areas, as offered
// in a country select.
//
// Corresponds to liverty_music.entity.v1.Country.
type Country struct {
	// Code is the ISO 3166-1 alpha-2 code: KR.
	Code string
	// NameEN is the English territory name: South Korea.
	NameEN string
	// NameJA is the Japanese territory name (韓国); nil when none is
	// published.
	NameJA *string
}

// CountryAreas is what a venue in one country is confirmed from: the
// country's first-level Areas, its regions and its time zones.
type CountryAreas struct {
	// Areas are the first-level Areas, in code order, each with its region
	// codes.
	Areas []*Area
	// Regions are the regions, in code order.
	Regions []*Area
	// TimeZones are the zones some part of the country lies in, in name
	// order.
	TimeZones []*AreaTimeZone
}

// AreaRepository reads the Area reference data.
type AreaRepository interface {
	// Resolve returns the one first-level Area a code or a name stands for.
	// The text is trimmed. A text in the form of an Area code, in any letter
	// case, matches that code; every text also matches an English name with
	// letter case ignored, or a Japanese name with or without its 都, 道, 府 or
	// 県, within country when it is given. A region never matches. Each match
	// leads to a first-level Area through its replacement and then its
	// parents.
	//
	// # Possible errors
	//
	//   - InvalidArgument: the text is empty after trimming, or country is
	//     not two uppercase letters.
	//   - NotFound: nothing matches, or the matches lead to more than one
	//     first-level Area.
	Resolve(ctx context.Context, text string, country *string) (*Area, error)

	// ListByCountry returns the country's first-level Areas with their
	// region codes, its regions and its time zones. A country with none of
	// them yields three empty lists.
	//
	// # Possible errors
	//
	//   - InvalidArgument: country is not two uppercase letters.
	ListByCountry(ctx context.Context, country string) (*CountryAreas, error)

	// ListCountries returns, in code order, every country or territory that
	// has first-level Areas, with its names.
	ListCountries(ctx context.Context) ([]*Country, error)
}

package entity

import (
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// CatalogArtist is an artist as the music catalog (MusicBrainz) records it,
// not a registered [Artist]: a fan or an admin compares the CatalogArtists that
// share a registered Artist's name to decide which one that Artist is. Its life span
// is Begin, End and ActivityEnded together.
//
// See [CatalogArtistProto] for the wire representation.
//
// [CatalogArtistProto]: https://github.com/liverty-music/specification/blob/main/proto/liverty_music/entity/v1/catalog_artist.proto
type CatalogArtist struct {
	// MBID is the artist's identifier in the catalog.
	MBID string
	// Name is the artist's name in the catalog.
	Name string
	// Country is the ISO 3166-1 alpha-2 code of the country the catalog
	// associates with the artist; nil when it records none.
	Country *string
	// Begin is when the artist's activity began, as precise as the catalog
	// records it; nil when it records no beginning.
	Begin *ActivityDate
	// End is when the artist's activity ended, as precise as the catalog
	// records it; nil while it records no end.
	End *ActivityDate
	// ActivityEnded reports whether the catalog marks the artist's activity
	// as ended. The catalog records it apart from End, so it can be true while
	// End is nil.
	ActivityEnded bool
	// Disambiguation is the catalog's short note that tells the artist apart
	// from others of the same name; nil when the catalog has none.
	Disambiguation *string
	// OfficialSiteURL is the artist's official homepage, chosen with
	// [SelectOfficialSite]; nil when the catalog has no active official
	// homepage link, and for every namesake recorded since the MBID check
	// stopped reading homepages.
	OfficialSiteURL *string
	// LocalName is the artist's name as the knowledge base writes it in
	// Japanese; nil when the knowledge base has no entry for the artist or no
	// Japanese name.
	LocalName *string
	// Description is the knowledge base's short description of the artist in
	// Japanese; nil when the knowledge base has no entry for the artist or no
	// Japanese description.
	Description *string

	// Aliases are the other names the catalog records for the artist. They
	// are read from the catalog's dump into Liverty Music's copy; a
	// CatalogArtist built from a knowledge-base lookup has none.
	Aliases []CatalogAlias
	// ReleaseCountries are the ISO 3166-1 alpha-2 codes of the countries the
	// artist's releases came out in, each once. A release published for the
	// whole world counts for no country. They only decide the artist's
	// markets (see [CatalogArtist.IsRelevantTo]) and are not stored.
	ReleaseCountries []string
	// HasKnowledgeBaseEntry reports whether the catalog links the artist to a
	// knowledge-base (Wikidata) entry, the signal that the artist is well
	// known.
	HasKnowledgeBaseEntry bool
	// OfficialSiteLinks are the artist's official-homepage links in the
	// catalog, in the catalog's order. [SelectOfficialSite] picks the
	// official site among them.
	OfficialSiteLinks []OfficialSiteRelation
}

// CatalogAliasType is the kind of an alias in the music catalog.
type CatalogAliasType string

// The alias types the catalog distinguishes; an alias of no type has the
// empty value.
const (
	// CatalogAliasTypeArtistName is another name the artist is credited by.
	CatalogAliasTypeArtistName CatalogAliasType = "artist_name"
	// CatalogAliasTypeLegalName is the artist's legal name.
	CatalogAliasTypeLegalName CatalogAliasType = "legal_name"
	// CatalogAliasTypeSearchHint is a spelling that only helps a search find
	// the artist and is not a name of it.
	CatalogAliasTypeSearchHint CatalogAliasType = "search_hint"
)

// CatalogAlias is one alias of a [CatalogArtist].
type CatalogAlias struct {
	// Name is the alias as the catalog writes it.
	Name string
	// Locale is the catalog's locale of the alias ("ja", "en_US"); nil when
	// the catalog gives none.
	Locale *string
	// Type is the alias's type, empty when the catalog gives none.
	Type CatalogAliasType
	// Primary reports whether the alias is the primary one for its locale.
	Primary bool
}

// Market is a country with the language fans there read names in. A
// [CatalogArtist] is relevant to a market by its own data; see
// [CatalogArtist.IsRelevantTo].
type Market struct {
	// Country is an ISO 3166-1 alpha-2 code in upper case ("JP").
	Country string
	// Language is an ISO 639-1 code in lower case ("ja").
	Language string
}

// String returns the market as "JP:ja", the form [ParseMarkets] reads.
func (m Market) String() string { return m.Country + ":" + m.Language }

// ParseMarkets reads a comma-separated list of markets, each "COUNTRY:lang"
// such as "JP:ja,KR:ko". A market is listed once.
//
// # Possible errors
//
//   - InvalidArgument: the list is empty, an item is not a two-letter upper
//     case country and a two-letter lower case language joined by a colon, or
//     a market is listed twice.
func ParseMarkets(list string) ([]Market, error) {
	var markets []Market
	seen := make(map[Market]bool)
	for item := range strings.SplitSeq(list, ",") {
		item = strings.TrimSpace(item)
		country, language, ok := strings.Cut(item, ":")
		if !ok || !isLetters(country, 2, unicode.IsUpper) || !isLetters(language, 2, unicode.IsLower) {
			return nil, apperr.New(codes.InvalidArgument, "a market must be a country and a language such as JP:ja",
				slog.String("market", item))
		}
		m := Market{Country: country, Language: language}
		if seen[m] {
			return nil, apperr.New(codes.InvalidArgument, "a market is listed twice", slog.String("market", item))
		}
		seen[m] = true
		markets = append(markets, m)
	}
	return markets, nil
}

func isLetters(s string, n int, kind func(rune) bool) bool {
	if len(s) != n {
		return false
	}
	for _, r := range s {
		if !kind(r) {
			return false
		}
	}
	return true
}

// IsRelevantTo reports whether the artist matters to fans of the market,
// judged by the artist's own data: its activity has not ended and either its
// country is the market's, or it has a knowledge-base entry and either came
// out with a release in the market's country or has a name in the market's
// language. A name is in the language when an alias carries that language's
// locale and, for Japanese, also when the name or an alias contains kana or
// kanji.
func (c *CatalogArtist) IsRelevantTo(m Market) bool {
	if c.ActivityEnded {
		return false
	}
	if c.Country != nil && *c.Country == m.Country {
		return true
	}
	if !c.HasKnowledgeBaseEntry {
		return false
	}
	if slices.Contains(c.ReleaseCountries, m.Country) {
		return true
	}
	return c.hasNameIn(m.Language)
}

// WorldwideReleaseCountry is the code the catalog gives a release published
// for the whole world. It is no country.
const WorldwideReleaseCountry = "XW"

// SetReleaseCountries sets ReleaseCountries from the country codes of the
// releases crediting the artist, which may repeat: each country once, in
// alphabetical order. A worldwide release ([WorldwideReleaseCountry]) and a
// release with no country ("") add none; with no country left the artist
// has no ReleaseCountries.
func (c *CatalogArtist) SetReleaseCountries(codes []string) {
	var countries []string
	for _, code := range codes {
		if code == "" || code == WorldwideReleaseCountry || slices.Contains(countries, code) {
			continue
		}
		countries = append(countries, code)
	}
	slices.Sort(countries)
	c.ReleaseCountries = countries
}

// NamesakeMatch tells how a catalog artist is a namesake of a name.
type NamesakeMatch int

const (
	// NotNamesake means neither the artist's name nor an alias equals the name.
	NotNamesake NamesakeMatch = iota
	// NamesakeByName means the artist's name equals the name.
	NamesakeByName
	// NamesakeByAlias means an alias equals the name and the artist's name does not.
	NamesakeByAlias
)

// NamesakeOf reports whether the artist is a namesake of name: by its name when
// the name equals name ignoring letter case, otherwise by an alias when one of
// its aliases does. Only letter case is ignored: a name in another width or the
// other kana (「よるしか」 for ヨルシカ) is not the same name, and a name that only
// resembles it ("Adore" for "Ado") is not either.
func (c *CatalogArtist) NamesakeOf(name string) NamesakeMatch {
	if strings.EqualFold(c.Name, name) {
		return NamesakeByName
	}
	if slices.ContainsFunc(c.Aliases, func(a CatalogAlias) bool { return strings.EqualFold(a.Name, name) }) {
		return NamesakeByAlias
	}
	return NotNamesake
}

// OrderNamesakes returns the candidates that are namesakes of name (see
// [CatalogArtist.NamesakeOf]): first those that are by their name, then those
// that are only by an alias, each group in the order of candidates.
func OrderNamesakes(name string, candidates []*CatalogArtist) []*CatalogArtist {
	byName := make([]*CatalogArtist, 0, len(candidates))
	var byAlias []*CatalogArtist
	for _, c := range candidates {
		switch c.NamesakeOf(name) {
		case NamesakeByName:
			byName = append(byName, c)
		case NamesakeByAlias:
			byAlias = append(byAlias, c)
		case NotNamesake:
		}
	}
	return append(byName, byAlias...)
}

// hasNameIn reports whether the artist has a name in the language.
func (c *CatalogArtist) hasNameIn(language string) bool {
	for _, a := range c.Aliases {
		if a.Locale != nil {
			if lang, _, _ := strings.Cut(*a.Locale, "_"); lang == language {
				return true
			}
		}
	}
	if language != "ja" {
		return false
	}
	if hasJapaneseScript(c.Name) {
		return true
	}
	for _, a := range c.Aliases {
		if hasJapaneseScript(a.Name) {
			return true
		}
	}
	return false
}

// hasJapaneseScript reports whether s contains hiragana, katakana or kanji.
func hasJapaneseScript(s string) bool {
	for _, r := range s {
		if unicode.In(r, unicode.Hiragana, unicode.Katakana, unicode.Han) {
			return true
		}
	}
	return false
}

// ActivityDate is a day an artist's activity began or ended, as precise as the
// music catalog records it: a year, a year and month (Day 0), or a full date.
type ActivityDate struct {
	// Year is always set.
	Year int
	// Month is 1 to 12, or 0 when only the year is known.
	Month int
	// Day is 1 to 31, or 0 when only the year and month are known.
	Day int
}

// String returns the date as the music catalog writes it: "1995", "1995-10"
// or "1995-10-02".
func (d ActivityDate) String() string {
	switch {
	case d.Month == 0:
		return fmt.Sprintf("%04d", d.Year)
	case d.Day == 0:
		return fmt.Sprintf("%04d-%02d", d.Year, d.Month)
	default:
		return fmt.Sprintf("%04d-%02d-%02d", d.Year, d.Month, d.Day)
	}
}

// ParseActivityDate parses a partial date of the music catalog ("1995",
// "1995-10" or "1995-10-02"); nil for an empty or malformed one.
func ParseActivityDate(s string) *ActivityDate {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "-")
	if len(parts) > 3 {
		return nil
	}
	var nums [3]int
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil
		}
		nums[i] = n
	}
	if nums[0] < 1 || nums[0] > 9999 || nums[1] < 0 || nums[1] > 12 || nums[2] < 0 || nums[2] > 31 {
		return nil
	}
	return &ActivityDate{Year: nums[0], Month: nums[1], Day: nums[2]}
}

// Validate checks that the CatalogArtist has an MBID of 36 characters and a
// name.
//
// # Possible errors
//
//   - InvalidArgument: the MBID is not 36 characters long, or the name is
//     empty.
func (c *CatalogArtist) Validate() error {
	if err := ValidateMBID(c.MBID); err != nil {
		return err
	}
	if c.Name == "" {
		return apperr.New(codes.InvalidArgument, "catalog artist name must not be empty", slog.String("mbid", c.MBID))
	}
	return nil
}

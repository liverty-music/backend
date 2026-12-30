package entity

// The number of artists ListTop returns for a limit of 0, and the largest a
// caller may ask for.
const (
	DefaultTopLimit int32 = 50
	MaxTopLimit     int32 = 100
)

// topCountryCodes maps the English country names the fan app derives from
// a device's time zone (frontend src/util/detect-country.ts) to their ISO
// 3166-1 alpha-2 codes, the country_code of a venue. These are the only
// names ListTop recognizes; they are not all CLDR names ("Czech Republic",
// "Turkey"), so the countries table cannot stand in for this one.
var topCountryCodes = map[string]string{
	"Japan":                "JP",
	"South Korea":          "KR",
	"China":                "CN",
	"Taiwan":               "TW",
	"Singapore":            "SG",
	"Thailand":             "TH",
	"Indonesia":            "ID",
	"Philippines":          "PH",
	"Vietnam":              "VN",
	"Malaysia":             "MY",
	"India":                "IN",
	"United States":        "US",
	"Canada":               "CA",
	"Mexico":               "MX",
	"Brazil":               "BR",
	"Argentina":            "AR",
	"Chile":                "CL",
	"Colombia":             "CO",
	"Peru":                 "PE",
	"United Kingdom":       "GB",
	"Germany":              "DE",
	"France":               "FR",
	"Italy":                "IT",
	"Spain":                "ES",
	"Netherlands":          "NL",
	"Belgium":              "BE",
	"Switzerland":          "CH",
	"Austria":              "AT",
	"Sweden":               "SE",
	"Norway":               "NO",
	"Denmark":              "DK",
	"Finland":              "FI",
	"Poland":               "PL",
	"Czech Republic":       "CZ",
	"Hungary":              "HU",
	"Portugal":             "PT",
	"Ireland":              "IE",
	"Greece":               "GR",
	"Romania":              "RO",
	"Turkey":               "TR",
	"Russia":               "RU",
	"Ukraine":              "UA",
	"Australia":            "AU",
	"New Zealand":          "NZ",
	"United Arab Emirates": "AE",
	"Israel":               "IL",
	"South Africa":         "ZA",
	"Egypt":                "EG",
	"Nigeria":              "NG",
}

// TopCountryCode returns the country code ListTop orders by for the country
// name, and false when ListTop does not recognize the name, the empty one
// included.
func TopCountryCode(name string) (string, bool) {
	code, ok := topCountryCodes[name]
	return code, ok
}

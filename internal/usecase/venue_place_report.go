package usecase

import (
	"context"
	"log/slog"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/pannpers/go-logging/logging"
)

// LogKeyVenuePlacesToCheck is the message of the WARNING that names the
// Venues whose place may be the wrong one, once for a concert discovery batch
// or a coordinates refresh run. The alert policy "Venue Places To Check"
// matches it and puts its venue_count and venues fields in the message to the
// admins.
const LogKeyVenuePlacesToCheck = "venue places to check"

// venueNamesMaxChars bounds the venues field, which the alert shows as a
// label of at most 1,024.
const venueNamesMaxChars = 1000

// venueNamesSeparator separates the names of the venues field.
const venueNamesSeparator = " / "

// venuePlaceToCheck is a Venue whose place may be the wrong one: it was given
// a place that does not have the listed name, or its place was removed. The
// create-from-discovered workflow records it in a step, so the JSON names are
// part of its wire contract.
type venuePlaceToCheck struct {
	VenueID string `json:"venue_id"`
	// Name is the listed venue name the place was searched by, or the
	// Venue's name when it has none.
	Name      string `json:"listed_venue_name"`
	AdminArea string `json:"admin_area,omitempty"`
	// PlaceID is the place the Venue was given; "" when its place was removed.
	PlaceID string `json:"place_id,omitempty"`
	// MapURL shows the place in Google Maps, where an admin judges it.
	MapURL string `json:"map_url"`
}

func newVenuePlaceToCheck(venueID, name string, adminArea *string, placeID string) venuePlaceToCheck {
	query := url.Values{"api": {"1"}, "query": {name}}
	if placeID != "" {
		query.Set("query_place_id", placeID)
	}
	v := venuePlaceToCheck{VenueID: venueID, Name: name, PlaceID: placeID, MapURL: "https://www.google.com/maps/search/?" + query.Encode()}
	if adminArea != nil {
		v.AdminArea = *adminArea
	}
	return v
}

// reportVenuePlaces tells the admins of the Venues with one WARNING, and
// logs nothing when there is none. One entry holds them all, because Cloud
// Monitoring opens at most 2 alerts a minute for one log-based policy.
func reportVenuePlaces(ctx context.Context, logger *logging.Logger, venues []venuePlaceToCheck) {
	if len(venues) == 0 {
		return
	}
	logger.Warn(ctx, LogKeyVenuePlacesToCheck,
		slog.Int("venue_count", len(venues)),
		slog.String("venues", venueNames(venues)),
		slog.Any("places", venues),
	)
}

// venueNames lists the names of the Venues, as many as fit whole in
// [venueNamesMaxChars] characters.
func venueNames(venues []venuePlaceToCheck) string {
	var b strings.Builder
	chars := 0
	for _, v := range venues {
		separator := ""
		if b.Len() > 0 {
			separator = venueNamesSeparator
		}
		n := utf8.RuneCountInString(separator) + utf8.RuneCountInString(v.Name)
		if chars+n > venueNamesMaxChars {
			break
		}
		chars += n
		b.WriteString(separator)
		b.WriteString(v.Name)
	}
	return b.String()
}

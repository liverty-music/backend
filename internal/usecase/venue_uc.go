package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"

	"github.com/liverty-music/backend/internal/entity"
)

const (
	// searchPlacesMinChars and searchPlacesMaxChars bound a venue search text,
	// counted in characters after trimming spaces.
	searchPlacesMinChars = 2
	searchPlacesMaxChars = 100
)

// PlaceDraft is what a picked place no Venue holds would become, for the
// member to edit or confirm before saving the event.
type PlaceDraft struct {
	// Name is the place's name in the map catalog.
	Name string
	// CountryCode is the ISO 3166-1 alpha-2 code of the place's country.
	CountryCode string
	// SuggestedAdminArea is the first-level Area the place's address
	// suggests; nil when it suggests none.
	SuggestedAdminArea *string
	// TimeZone is the suggested Area's zone, else the catalog's zone for the
	// place when it is one of the country's zones; nil otherwise.
	TimeZone *string
}

// ResolvedPlace is the result of ResolvePlace: exactly one of Venue and Draft
// is set.
type ResolvedPlace struct {
	// Venue is the Venue holding the place id.
	Venue *entity.Venue
	// Draft is the place draft when no Venue holds the place id.
	Draft *PlaceDraft
}

// VenueUseCase looks up venues in the map catalog for an organizer who is
// authoring a concert.
type VenueUseCase interface {
	// Search looks up a venue name in the map catalog for the caller's
	// Organizer while it authors a concert, and returns the catalog's
	// candidates unchanged. It stores nothing: a Venue is matched or created
	// only when a concert is saved with the picked place.
	//
	// # Possible errors
	//
	//  - InvalidArgument: The text is shorter than 2 or longer than 100
	//    characters after trimming spaces; the catalog is not called.
	//  - Unavailable: The map catalog cannot be reached.
	Search(ctx context.Context, callerOrgID, text string) ([]*entity.MapPlaceCandidate, error)

	// ResolvePlace tells a member who picked a place what it will be: the
	// Venue holding the place id (the map catalog is then not read), or a
	// place draft from the map catalog's place and its country's Areas. It
	// stores nothing.
	//
	// # Possible errors
	//
	//  - InvalidArgument: The place id is empty; nothing is read.
	//  - NotFound: The map catalog has no place with the id.
	//  - Unavailable: The map catalog cannot be reached.
	ResolvePlace(ctx context.Context, callerOrgID, placeID string) (*ResolvedPlace, error)

	// RefreshCoordinates keeps the Venues' coordinates, a cache of the map
	// catalog, within [entity.CoordinatesMaxAge]. It lists up to
	// [CoordinatesRefreshBatch] Venues due at start, reads each one's
	// coordinates again one at a time and stores them (or removes them when
	// the place no longer exists), then removes every coordinate fetched more
	// than [entity.CoordinatesMaxAge] before start, also when listing failed.
	// A Venue whose place has no coordinates or whose read fails is left
	// unchanged for the next run.
	//
	// # Possible errors
	//
	// The first failure of listing, of removing expired coordinates, or of a
	// read other than NotFound, returned after the rest of the run is done.
	RefreshCoordinates(ctx context.Context, start time.Time) (*CoordinatesRefreshSummary, error)
}

// CoordinatesRefreshBatch is the most Venues one RefreshCoordinates run reads
// from the map catalog.
const CoordinatesRefreshBatch = 1000

// CoordinatesRefreshSummary counts what one RefreshCoordinates run did.
type CoordinatesRefreshSummary struct {
	// Due is how many Venues were listed for a refresh.
	Due int
	// Refreshed is how many got coordinates just read.
	Refreshed int
	// Replaced is how many were given another place because theirs no longer
	// exists.
	Replaced int
	// Removed is how many lost their place, and with it their coordinates,
	// because it no longer exists and no other could be given.
	Removed int
	// Failed is how many could not be refreshed and were left unchanged.
	Failed int
	// Expired is how many lost coordinates older than the maximum age.
	Expired int64
}

// venueUseCase implements [VenueUseCase].
type venueUseCase struct {
	mapCatalog    entity.VenueMapCatalog
	placeSearcher entity.VenuePlaceSearcher
	venues        entity.VenueRepository
	areas         entity.AreaRepository
	logger        *logging.Logger
}

var _ VenueUseCase = (*venueUseCase)(nil)

// NewVenueUseCase creates a VenueUseCase over the map catalog, the place
// search concert discovery uses, the Venues and the Area reference data.
func NewVenueUseCase(mapCatalog entity.VenueMapCatalog, placeSearcher entity.VenuePlaceSearcher, venues entity.VenueRepository, areas entity.AreaRepository, logger *logging.Logger) VenueUseCase {
	return &venueUseCase{mapCatalog: mapCatalog, placeSearcher: placeSearcher, venues: venues, areas: areas, logger: logger}
}

// ResolvePlace implements [VenueUseCase].
func (uc *venueUseCase) ResolvePlace(ctx context.Context, _ string, placeID string) (*ResolvedPlace, error) {
	if strings.TrimSpace(placeID) == "" {
		return nil, apperr.New(codes.InvalidArgument, "place id is required")
	}
	venue, err := uc.venues.GetByPlaceID(ctx, placeID)
	if err == nil {
		return &ResolvedPlace{Venue: venue}, nil
	}
	if !errors.Is(err, apperr.ErrNotFound) {
		return nil, fmt.Errorf("get venue by place id: %w", err)
	}

	place, err := uc.mapCatalog.GetPlace(ctx, placeID)
	if err != nil {
		return nil, fmt.Errorf("get place from map catalog: %w", err)
	}
	draft := &PlaceDraft{Name: place.Name, CountryCode: place.CountryCode, SuggestedAdminArea: place.SuggestedAdminArea}
	if place.CountryCode == "" {
		return &ResolvedPlace{Draft: draft}, nil
	}
	country, err := uc.areas.ListByCountry(ctx, place.CountryCode)
	if err != nil {
		return nil, fmt.Errorf("list areas of %s: %w", place.CountryCode, err)
	}
	draft.TimeZone = draftTimeZone(country, place)
	return &ResolvedPlace{Draft: draft}, nil
}

// draftTimeZone is the suggested Area's zone when it has one, else the
// catalog's zone for the place when it is one of the country's zones.
func draftTimeZone(country *entity.CountryAreas, place *entity.MapPlace) *string {
	if place.SuggestedAdminArea != nil {
		for _, a := range country.Areas {
			if a.Code == *place.SuggestedAdminArea && a.TimeZone != nil {
				return a.TimeZone
			}
		}
	}
	if place.TimeZone != nil && slices.ContainsFunc(country.TimeZones, func(z *entity.AreaTimeZone) bool {
		return z.Name == *place.TimeZone
	}) {
		return place.TimeZone
	}
	return nil
}

// Search implements [VenueUseCase].
func (uc *venueUseCase) Search(ctx context.Context, _ string, text string) ([]*entity.MapPlaceCandidate, error) {
	trimmed := strings.TrimSpace(text)
	if n := utf8.RuneCountInString(trimmed); n < searchPlacesMinChars || n > searchPlacesMaxChars {
		return nil, apperr.New(codes.InvalidArgument,
			fmt.Sprintf("venue search text must be %d to %d characters", searchPlacesMinChars, searchPlacesMaxChars))
	}
	candidates, err := uc.mapCatalog.SearchPlaces(ctx, trimmed)
	if err != nil {
		return nil, fmt.Errorf("search places in map catalog: %w", err)
	}
	return candidates, nil
}

// RefreshCoordinates implements [VenueUseCase].
func (uc *venueUseCase) RefreshCoordinates(ctx context.Context, start time.Time) (*CoordinatesRefreshSummary, error) {
	summary := &CoordinatesRefreshSummary{}
	var errs []error
	due, err := uc.venues.ListCoordinatesDue(ctx, start, CoordinatesRefreshBatch)
	if err != nil {
		errs = append(errs, fmt.Errorf("list venues due for coordinates: %w", err))
	}
	summary.Due = len(due)
	var toCheck []venuePlaceToCheck
	for _, v := range due {
		if err := uc.refreshVenueCoordinates(ctx, v, summary, &toCheck); err != nil {
			summary.Failed++
			errs = append(errs, fmt.Errorf("refresh coordinates of venue %s: %w", v.ID, err))
		}
	}
	expired, err := uc.venues.ClearExpiredCoordinates(ctx, start)
	if err != nil {
		errs = append(errs, fmt.Errorf("clear expired coordinates: %w", err))
	}
	summary.Expired = expired
	reportVenuePlaces(ctx, uc.logger, toCheck)
	if len(errs) > 0 {
		return summary, errs[0]
	}
	return summary, nil
}

// refreshVenueCoordinates reads one Venue's coordinates again and stores
// them, looks the place up again when it no longer exists, and leaves the
// Venue unchanged when the place has no coordinates.
func (uc *venueUseCase) refreshVenueCoordinates(ctx context.Context, v *entity.Venue, summary *CoordinatesRefreshSummary, toCheck *[]venuePlaceToCheck) error {
	if v.GooglePlaceID == nil {
		return nil
	}
	coords, err := uc.mapCatalog.GetPlaceCoordinates(ctx, *v.GooglePlaceID)
	switch {
	case errors.Is(err, apperr.ErrNotFound):
		return uc.replaceLostPlace(ctx, v, summary, toCheck)
	case err != nil:
		return fmt.Errorf("read place coordinates: %w", err)
	case coords.Coordinates == nil:
		return nil
	}
	if err := uc.venues.SetCoordinates(ctx, v.ID, coords); err != nil {
		return fmt.Errorf("store coordinates: %w", err)
	}
	summary.Refreshed++
	return nil
}

// replaceLostPlace gives a Venue whose place the map catalog no longer has
// the place a search for it picks, by the rule concert discovery uses. It
// removes the lost place when no place is picked, when the catalog does not
// have the picked one either, or when another Venue holds it. On any other
// failure the Venue stays unchanged and the next run looks it up again.
func (uc *venueUseCase) replaceLostPlace(ctx context.Context, v *entity.Venue, summary *CoordinatesRefreshSummary, toCheck *[]venuePlaceToCheck) error {
	name, area := v.Name, ""
	if v.ListedVenueName != nil {
		name = *v.ListedVenueName
	}
	if v.AdminArea != nil {
		area = *v.AdminArea
	}
	places, err := uc.placeSearcher.SearchPlace(ctx, name, area)
	if err != nil {
		return fmt.Errorf("search the lost place: %w", err)
	}
	picked, hasListedName := entity.SelectVenuePlace(name, v.AdminArea, places)
	if picked == nil {
		return uc.removeLostPlace(ctx, v, name, summary, toCheck)
	}
	coords, err := uc.mapCatalog.GetPlaceCoordinates(ctx, picked.ProviderUserID)
	if errors.Is(err, apperr.ErrNotFound) {
		return uc.removeLostPlace(ctx, v, name, summary, toCheck)
	}
	if err != nil {
		return fmt.Errorf("read the picked place's coordinates: %w", err)
	}
	place := &entity.VenuePlaceRef{PlaceID: picked.ProviderUserID}
	if coords.Coordinates != nil {
		place.Coordinates = coords
	}
	err = uc.venues.ReplacePlace(ctx, v.ID, place)
	if errors.Is(err, apperr.ErrAlreadyExists) {
		return uc.removeLostPlace(ctx, v, name, summary, toCheck)
	}
	if err != nil {
		return fmt.Errorf("replace the lost place: %w", err)
	}
	summary.Replaced++
	// The Venue no longer holds the lost place id: this entry is what a
	// wrong replacement is set back from.
	uc.logger.Info(ctx, "replaced a lost venue place",
		slog.String("venue_id", v.ID),
		slog.String("venue_name", name),
		slog.String("lost_place_id", *v.GooglePlaceID),
		slog.String("new_place_id", picked.ProviderUserID),
	)
	if !hasListedName {
		*toCheck = append(*toCheck, newVenuePlaceToCheck(v.ID, name, v.AdminArea, picked.ProviderUserID))
	}
	return nil
}

// removeLostPlace removes the Venue's lost place without a replacement.
func (uc *venueUseCase) removeLostPlace(ctx context.Context, v *entity.Venue, name string, summary *CoordinatesRefreshSummary, toCheck *[]venuePlaceToCheck) error {
	if err := uc.venues.ReplacePlace(ctx, v.ID, nil); err != nil {
		return fmt.Errorf("remove the lost place: %w", err)
	}
	summary.Removed++
	uc.logger.Info(ctx, "removed a lost venue place",
		slog.String("venue_id", v.ID),
		slog.String("venue_name", name),
		slog.String("lost_place_id", *v.GooglePlaceID),
	)
	*toCheck = append(*toCheck, newVenuePlaceToCheck(v.ID, name, v.AdminArea, ""))
	return nil
}

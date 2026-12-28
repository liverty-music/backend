package google

import (
	"context"
	"slices"

	"github.com/liverty-music/backend/internal/entity"
)

// PlaceSearcher adapts the Google Maps client to satisfy entity.VenuePlaceSearcher.
type PlaceSearcher struct {
	client *Client
}

// NewPlaceSearcher returns an entity.VenuePlaceSearcher backed by the Google Maps Places API.
func NewPlaceSearcher(c *Client) *PlaceSearcher {
	return &PlaceSearcher{client: c}
}

// noHallTypes are the place types (developers.google.com/maps/documentation/
// places/web-service/place-types) of places that can be no hall: areas, roads,
// crossings and the stations, stops and airports of public transport.
var noHallTypes = map[string]bool{
	"political":          true,
	"route":              true,
	"intersection":       true,
	"transit_station":    true,
	"transit_stop":       true,
	"bus_station":        true,
	"bus_stop":           true,
	"train_station":      true,
	"subway_station":     true,
	"light_rail_station": true,
	"tram_stop":          true,
	"airport":            true,
}

// SearchPlace implements entity.VenuePlaceSearcher.
func (s *PlaceSearcher) SearchPlace(ctx context.Context, name, adminArea string) ([]*entity.VenuePlace, error) {
	places, err := s.client.SearchText(ctx, name, adminArea)
	if err != nil {
		return nil, err
	}
	result := make([]*entity.VenuePlace, 0, len(places))
	for _, place := range places {
		if slices.ContainsFunc(place.Types, func(t string) bool { return noHallTypes[t] }) {
			continue
		}
		var coords *entity.Coordinates
		if place.Latitude != nil && place.Longitude != nil {
			coords = &entity.Coordinates{Latitude: *place.Latitude, Longitude: *place.Longitude}
		}
		area, err := s.client.suggestArea(ctx, place.CountryCode, place.Region)
		if err != nil {
			return nil, err
		}
		result = append(result, &entity.VenuePlace{
			ProviderUserID: place.PlaceID,
			Name:           place.Name,
			Coordinates:    coords,
			CountryCode:    place.CountryCode,
			AdminArea:      area,
		})
	}
	return result, nil
}

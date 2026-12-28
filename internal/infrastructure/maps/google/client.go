// Package google provides a client for the Google Maps Places API (New).
//
// This client uses Text Search (New) to find the candidate places of a
// discovered concert's venue, Autocomplete (New) to list the places a member
// picks a venue from, and Place Details (New) to read one place by its id.
// It authenticates via OAuth 2.0 using Application Default Credentials (ADC),
// which integrates with GKE Workload Identity for automatic token management.
//
// For more details, refer to:
//   - https://developers.google.com/maps/documentation/places/web-service/text-search
//   - https://developers.google.com/maps/documentation/places/web-service/place-autocomplete
package google

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/time/rate"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/api"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

const defaultBaseURL = "https://places.googleapis.com/v1/places:searchText"

// Place represents a Google Maps place (venue) result.
type Place struct {
	// PlaceID is the stable Google Maps Place ID.
	PlaceID string
	// Name is the name of the place as returned by Google Maps.
	Name string
	// Types are the place types Google Maps gives the place.
	Types []string
	// CountryCode is the ISO 3166-1 alpha-2 code of the place's country.
	CountryCode string
	// Region holds the full and short names of the first-level area of the
	// place's address; nil when it names none.
	Region []string
	// Latitude is the WGS 84 latitude of the place.
	Latitude *float64
	// Longitude is the WGS 84 longitude of the place.
	Longitude *float64
}

// textSearchRequest is the JSON body for the Places Text Search (New) API.
type textSearchRequest struct {
	TextQuery    string `json:"textQuery"`
	LanguageCode string `json:"languageCode,omitempty"`
}

// textSearchResponse is the JSON response from the Places Text Search (New) API.
type textSearchResponse struct {
	Places []struct {
		ID          string `json:"id"`
		DisplayName struct {
			Text string `json:"text"`
		} `json:"displayName"`
		Types    []string `json:"types"`
		Location struct {
			Latitude  float64 `json:"latitude"`
			Longitude float64 `json:"longitude"`
		} `json:"location"`
		AddressComponents []addressComponent `json:"addressComponents"`
	} `json:"places"`
}

// placeDetailsInterval spaces the Place Details requests of one client. The
// project may make 600 a minute; the daily coordinate refresh reads hundreds
// at once, so it keeps to half of that and leaves the rest to the console.
const placeDetailsInterval = 200 * time.Millisecond

// Client is a Google Maps Places API (New) client.
type Client struct {
	httpClient  *http.Client
	tokenSource oauth2.TokenSource
	projectID   string
	baseURL     string
	// autocompleteURL is the Autocomplete (New) endpoint used by SearchPlaces.
	autocompleteURL string
	// detailsBaseURL is the Places resource collection used by GetPlace.
	detailsBaseURL string
	// areas resolves the region of a place's address to the first-level
	// Area it stands for; nil for a client that never needs it.
	areas entity.AreaRepository
	// details paces the Place Details requests of this client.
	details *rate.Limiter
	logger  *logging.Logger
}

// NewClient creates a new Google Maps Places client using the provided OAuth2
// TokenSource for authentication. The projectID is sent in the X-Goog-User-Project
// header for billing attribution. areas resolves the region of a place's
// address in GetPlace and the searcher and names the Area a search is in; it may
// be nil when neither is used.
func NewClient(ts oauth2.TokenSource, projectID string, httpClient *http.Client, areas entity.AreaRepository, logger *logging.Logger) *Client {
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: 10 * time.Second,
		}
	}
	return &Client{
		httpClient:      httpClient,
		tokenSource:     ts,
		projectID:       projectID,
		baseURL:         defaultBaseURL,
		autocompleteURL: defaultAutocompleteURL,
		detailsBaseURL:  defaultDetailsBaseURL,
		areas:           areas,
		details:         rate.NewLimiter(rate.Every(placeDetailsInterval), 1),
		logger:          logger.With(slog.String("component", "googlemaps")),
	}
}

// SearchText searches for a venue by name using the Google Maps Places Text
// Search (New) API. The query is the name followed by the name of the Area of
// code adminArea, when one is given. It returns the places Google Maps found, in
// its order of relevance, and an empty slice when it found none.
func (c *Client) SearchText(ctx context.Context, name, adminArea string) ([]Place, error) {
	c.logger.Info(ctx, "searching place", slog.String("venueName", name), slog.String("adminArea", adminArea))

	query := name
	if adminArea != "" {
		areaName, err := c.areaName(ctx, adminArea)
		if err != nil {
			return nil, err
		}
		query = fmt.Sprintf("%s %s", name, areaName)
	}

	body, err := json.Marshal(textSearchRequest{
		TextQuery:    query,
		LanguageCode: adminAreaToLanguage(adminArea),
	})
	if err != nil {
		return nil, apperr.Wrap(err, codes.Internal, "failed to marshal google maps request body")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL, bytes.NewReader(body))
	if err != nil {
		return nil, apperr.Wrap(err, codes.Internal, "failed to create google maps request")
	}

	token, err := c.tokenSource.Token()
	if err != nil {
		return nil, apperr.Wrap(err, codes.Unavailable, "failed to obtain oauth2 token for google maps")
	}
	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Goog-FieldMask", "places.id,places.displayName,places.types,places.location,places.addressComponents")
	req.Header.Set("X-Goog-User-Project", c.projectID)

	resp, err := c.httpClient.Do(req)
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err := api.FromHTTP(err, resp, "google maps places search failed"); err != nil {
		attrs := []slog.Attr{slog.String("venueName", name)}
		if resp != nil {
			attrs = append(attrs, slog.Int("statusCode", resp.StatusCode))
		}
		api.LogFailure(ctx, c.logger, "google maps search failed", err, attrs...)
		return nil, err
	}

	var data textSearchResponse
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return nil, apperr.Wrap(err, codes.Internal, "failed to decode google maps response")
	}

	return data.places(), nil
}

// places returns the places of a Text Search response, in its order.
func (r *textSearchResponse) places() []Place {
	places := make([]Place, 0, len(r.Places))
	for _, p := range r.Places {
		place := Place{PlaceID: p.ID, Name: p.DisplayName.Text, Types: p.Types}
		if p.Location.Latitude != 0 || p.Location.Longitude != 0 {
			lat := p.Location.Latitude
			lng := p.Location.Longitude
			place.Latitude = &lat
			place.Longitude = &lng
		}
		place.CountryCode, place.Region = countryAndRegion(p.AddressComponents)
		places = append(places, place)
	}
	return places
}

// areaName returns the name of the Area of code as a search query writes it:
// the Japanese one for an Area in Japan, the English one elsewhere. A code in
// the query is read as a place of its own ("US-GA" as the state).
func (c *Client) areaName(ctx context.Context, code string) (string, error) {
	area, err := c.areas.Resolve(ctx, code, nil)
	if errors.Is(err, apperr.ErrNotFound) || errors.Is(err, apperr.ErrInvalidArgument) {
		return "", apperr.Wrap(err, codes.Internal, "the admin area to search in is no Area", slog.String("adminArea", code))
	}
	if err != nil {
		return "", err
	}
	if area.CountryCode == "JP" && area.NameJA != nil {
		return *area.NameJA, nil
	}
	return area.NameEN, nil
}

// SetBaseURL overrides the API base URL. Intended for tests.
func (c *Client) SetBaseURL(u string) {
	c.baseURL = u
}

// SetAutocompleteURL overrides the Autocomplete (New) endpoint that
// SearchPlaces posts to. Intended for tests.
func (c *Client) SetAutocompleteURL(u string) {
	c.autocompleteURL = u
}

// SetDetailsBaseURL overrides the Places resource collection URL that
// GetPlace reads {url}/{place id} from. Intended for tests.
func (c *Client) SetDetailsBaseURL(u string) {
	c.detailsBaseURL = u
}

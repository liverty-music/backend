package google_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/maps/google"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestPlaceSearcher_SearchPlace_Coordinates(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		result     placeResult
		wantCoords bool
		wantLat    float64
		wantLng    float64
	}{
		{
			name: "both lat and lng present returns non-nil Coordinates",
			result: placeResult{
				ID:          "ChIJ001",
				DisplayName: placeDisplayName{Text: "Zepp Tokyo"},
				Location:    placeLocation{Latitude: 35.6250, Longitude: 139.7756},
			},
			wantCoords: true,
			wantLat:    35.6250,
			wantLng:    139.7756,
		},
		{
			name: "both lat and lng zero returns nil Coordinates",
			result: placeResult{
				ID:          "ChIJ002",
				DisplayName: placeDisplayName{Text: "Unknown Place"},
				Location:    placeLocation{Latitude: 0, Longitude: 0},
			},
			wantCoords: false,
		},
		{
			name: "only lat non-zero returns non-nil Coordinates",
			result: placeResult{
				ID:          "ChIJ003",
				DisplayName: placeDisplayName{Text: "Equator Venue"},
				Location:    placeLocation{Latitude: 35.0, Longitude: 0},
			},
			wantCoords: true,
			wantLat:    35.0,
			wantLng:    0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(textSearchResponse{
					Places: []placeResult{tt.result},
				})
			}))
			defer server.Close()

			client := google.NewClient(staticTokenSource(), "test-project", server.Client(), nil, testLogger(t))
			client.SetBaseURL(server.URL)
			searcher := google.NewPlaceSearcher(client)

			vps, err := searcher.SearchPlace(context.Background(), "test", "")
			require.NoError(t, err)
			require.Len(t, vps, 1)
			vp := vps[0]

			assert.Equal(t, tt.result.ID, vp.ProviderUserID)
			assert.Equal(t, tt.result.DisplayName.Text, vp.Name)

			if tt.wantCoords {
				require.NotNil(t, vp.Coordinates, "expected non-nil Coordinates")
				assert.InDelta(t, tt.wantLat, vp.Coordinates.Latitude, 0.0001)
				assert.InDelta(t, tt.wantLng, vp.Coordinates.Longitude, 0.0001)
			} else {
				assert.Nil(t, vp.Coordinates, "expected nil Coordinates")
			}
		})
	}
}

func TestPlaceSearcher_SearchPlace_Area(t *testing.T) {
	t.Parallel()

	areas := resolvingAreas(t, map[string]map[string]string{"US": {"California": "US-CA"}, "HK": {"HK": "HK"}})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Contains(t, r.Header.Get("X-Goog-FieldMask"), "places.addressComponents")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"places":[
			{"id":"sf","displayName":{"text":"The Independent"},"addressComponents":[
				{"longText":"California","shortText":"CA","types":["administrative_area_level_1"]},
				{"longText":"United States","shortText":"US","types":["country"]}]},
			{"id":"hk","displayName":{"text":"The Independent"},"addressComponents":[
				{"longText":"Hong Kong","shortText":"HK","types":["country"]}]},
			{"id":"elsewhere","displayName":{"text":"The Independent"},"addressComponents":[
				{"longText":"Nowhere","shortText":"NW","types":["administrative_area_level_1"]},
				{"longText":"United States","shortText":"US","types":["country"]}]},
			{"id":"nowhere","displayName":{"text":"The Independent"}}]}`))
	}))
	defer server.Close()

	client := google.NewClient(staticTokenSource(), "test-project", server.Client(), areas, testLogger(t))
	client.SetBaseURL(server.URL)

	// @spec components/entity/venue/search-place "Country and area of each place"
	places, err := google.NewPlaceSearcher(client).SearchPlace(context.Background(), "The Independent", "US-CA")

	require.NoError(t, err)
	require.Len(t, places, 4)
	assert.Equal(t, "US", places[0].CountryCode)
	require.NotNil(t, places[0].AdminArea)
	assert.Equal(t, "US-CA", *places[0].AdminArea)
	// @spec components/entity/venue/search-place "Territory without subdivisions"
	assert.Equal(t, "HK", places[1].CountryCode)
	require.NotNil(t, places[1].AdminArea)
	assert.Equal(t, "HK", *places[1].AdminArea)
	// @spec components/entity/venue/search-place "Region that matches no Area"
	assert.Equal(t, "US", places[2].CountryCode)
	assert.Nil(t, places[2].AdminArea)
	// @spec components/entity/venue/search-place "Address without a country"
	assert.Empty(t, places[3].CountryCode)
	assert.Nil(t, places[3].AdminArea)
}

func TestPlaceSearcher_SearchPlace_Places(t *testing.T) {
	t.Parallel()

	search := func(t *testing.T, body string) ([]string, []string, error) {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(server.Close)
		client := google.NewClient(staticTokenSource(), "test-project", server.Client(), areasByCode(t), testLogger(t))
		client.SetBaseURL(server.URL)

		places, err := google.NewPlaceSearcher(client).SearchPlace(context.Background(), "日本武道館", "JP-13")
		ids, names := []string{}, []string{}
		for _, p := range places {
			ids, names = append(ids, p.ProviderUserID), append(names, p.Name)
		}
		return ids, names, err
	}

	// @spec components/entity/venue/search-place "Known venue"
	t.Run("Known venue", func(t *testing.T) {
		ids, names, err := search(t, `{"places":[
			{"id":"ChIJ001","displayName":{"text":"日本武道館"}},
			{"id":"ChIJ002","displayName":{"text":"日本武道館 北の丸公園"}}]}`)

		require.NoError(t, err)
		assert.Equal(t, []string{"ChIJ001", "ChIJ002"}, ids, "each place with its place id, in the catalog's order")
		assert.Equal(t, []string{"日本武道館", "日本武道館 北の丸公園"}, names)
	})

	// @spec components/entity/venue/search-place "No match"
	t.Run("No match", func(t *testing.T) {
		ids, names, err := search(t, `{}`)

		require.NoError(t, err)
		assert.Empty(t, ids)
		assert.Empty(t, names)
	})
}

// areasByCode knows the Areas the searches of these tests are in, by code.
func areasByCode(t *testing.T) *mocks.MockAreaRepository {
	t.Helper()
	known := map[string]*entity.Area{
		"JP-07": {Code: "JP-07", CountryCode: "JP", NameEN: "Fukushima", NameJA: new("福島県")},
		"JP-23": {Code: "JP-23", CountryCode: "JP", NameEN: "Aichi", NameJA: new("愛知県")},
		"JP-13": {Code: "JP-13", CountryCode: "JP", NameEN: "Tokyo", NameJA: new("東京都")},
		"US-CA": {Code: "US-CA", CountryCode: "US", NameEN: "California"},
		"US-GA": {Code: "US-GA", CountryCode: "US", NameEN: "Georgia", NameJA: new("ジョージア州")},
		"US-NY": {Code: "US-NY", CountryCode: "US", NameEN: "New York"},
		"DE-BE": {Code: "DE-BE", CountryCode: "DE", NameEN: "Berlin"},
	}
	areas := mocks.NewMockAreaRepository(t)
	areas.EXPECT().Resolve(mock.Anything, mock.Anything, (*string)(nil)).RunAndReturn(
		func(_ context.Context, code string, _ *string) (*entity.Area, error) {
			if area, ok := known[code]; ok {
				return area, nil
			}
			return nil, apperr.New(codes.NotFound, "no area")
		}).Maybe()
	return areas
}

// searchRecorded searches name in area against a catalog that answers body,
// and returns the query sent and the ids of the places returned.
func searchRecorded(t *testing.T, name, area, body string) (string, []string, error) {
	t.Helper()
	var query string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Contains(t, r.Header.Get("X-Goog-FieldMask"), "places.types")
		var req struct {
			TextQuery string `json:"textQuery"`
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		query = req.TextQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	client := google.NewClient(staticTokenSource(), "test-project", server.Client(), areasByCode(t), testLogger(t))
	client.SetBaseURL(server.URL)

	places, err := google.NewPlaceSearcher(client).SearchPlace(context.Background(), name, area)
	ids := []string{}
	for _, p := range places {
		ids = append(ids, p.ProviderUserID)
	}
	return query, ids, err
}

func TestPlaceSearcher_SearchPlace_OnlyHalls(t *testing.T) {
	t.Parallel()

	// @spec components/entity/venue/search-place "Road found before the hall"
	t.Run("Road found before the hall", func(t *testing.T) {
		t.Parallel()
		_, ids, err := searchRecorded(t, "郡山#9", "JP-07", `{"places":[
			{"id":"road","displayName":{"text":"架空9号線"},"types":["route"]},
			{"id":"livehouse","displayName":{"text":"架空ライブハウス"},"types":["live_music_venue","point_of_interest","establishment"]}]}`)

		require.NoError(t, err)
		assert.Equal(t, []string{"livehouse"}, ids)
	})

	// @spec components/entity/venue/search-place "Name of a city"
	t.Run("Name of a city", func(t *testing.T) {
		t.Parallel()
		_, ids, err := searchRecorded(t, "Berlin, Germany", "DE-BE", `{"places":[
			{"id":"city","displayName":{"text":"Berlin"},"types":["locality","political"]}]}`)

		require.NoError(t, err)
		assert.Empty(t, ids)
	})

	// @spec components/entity/venue/search-place "Stop with the name of a hall"
	t.Run("Stop with the name of a hall", func(t *testing.T) {
		t.Parallel()
		_, ids, err := searchRecorded(t, "Terminal 5", "US-NY", `{"places":[
			{"id":"stop","displayName":{"text":"Terminal 5"},"types":["light_rail_station","transit_station","point_of_interest"]},
			{"id":"hall","displayName":{"text":"Terminal 5"},"types":["event_venue","point_of_interest"]}]}`)

		require.NoError(t, err)
		assert.Equal(t, []string{"hall"}, ids)
	})
}

func TestPlaceSearcher_SearchPlace_Query(t *testing.T) {
	t.Parallel()

	tests := []struct{ name, listed, area, want string }{
		{name: "Japanese name in Japan", listed: "郡山#9", area: "JP-07", want: "郡山#9 福島県"},
		{name: "English name elsewhere", listed: "The Eastern", area: "US-GA", want: "The Eastern Georgia"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			query, _, err := searchRecorded(t, tt.listed, tt.area, `{}`)

			require.NoError(t, err)
			assert.Equal(t, tt.want, query)
		})
	}

	t.Run("fail with Internal for a code that is no Area", func(t *testing.T) {
		t.Parallel()
		_, _, err := searchRecorded(t, "Hall", "ZZ-99", `{}`)

		assert.ErrorIs(t, err, apperr.ErrInternal)
	})
}

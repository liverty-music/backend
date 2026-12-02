package musicbrainz_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/music/musicbrainz"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testLogger(t *testing.T) *logging.Logger {
	t.Helper()
	l, _ := logging.New()
	return l
}

// Local types mirroring the unexported response types in the package under test.
type artistResponse struct {
	ID       string        `json:"id"`
	Name     string        `json:"name"`
	LifeSpan *lifeSpanJSON `json:"life-span,omitempty"`
}

type lifeSpanJSON struct {
	Begin string  `json:"begin,omitempty"`
	End   *string `json:"end"`
	Ended *bool   `json:"ended"`
}

type placeCoordinates struct {
	Latitude  string `json:"latitude"`
	Longitude string `json:"longitude"`
}

type placeEntry struct {
	ID          string           `json:"id"`
	Name        string           `json:"name"`
	Coordinates placeCoordinates `json:"coordinates"`
}

type placeSearchResponse struct {
	Places []placeEntry `json:"places"`
}

func TestClient_GetArtist(t *testing.T) {
	t.Parallel()

	type args struct {
		mbid string
	}
	type want struct {
		name          string
		mbid          string
		activityEnded bool
	}
	ended := true
	endDate := "2016-12-31"
	tests := []struct {
		name         string
		args         args
		statusCode   int
		responseBody any
		wantErr      error
		want         want
		invalidJSON  bool
	}{
		{
			// @spec components/entity/artist/get-artist "Known MBID"
			name:       "Known MBID",
			args:       args{mbid: "a74b1b7f-71a5-4011-9441-d0b5e4122711"},
			statusCode: http.StatusOK,
			responseBody: artistResponse{
				ID:   "a74b1b7f-71a5-4011-9441-d0b5e4122711",
				Name: "Radiohead",
			},
			wantErr: nil,
			want: want{
				name: "Radiohead",
				mbid: "a74b1b7f-71a5-4011-9441-d0b5e4122711",
			},
		},
		{
			// @spec components/entity/artist/get-artist "Ended activity"
			name:       "Ended activity",
			args:       args{mbid: "1b1ffb3e-b7a1-4b2f-8a4e-3c2b6ac29b0e"},
			statusCode: http.StatusOK,
			responseBody: artistResponse{
				ID:       "1b1ffb3e-b7a1-4b2f-8a4e-3c2b6ac29b0e",
				Name:     "SMAP",
				LifeSpan: &lifeSpanJSON{Begin: "1988", End: &endDate, Ended: &ended},
			},
			want: want{
				name:          "SMAP",
				mbid:          "1b1ffb3e-b7a1-4b2f-8a4e-3c2b6ac29b0e",
				activityEnded: true,
			},
		},
		{
			// @spec components/entity/artist/get-artist "Ended activity without an end date"
			name:       "Ended activity without an end date",
			args:       args{mbid: "0383dadf-2a4e-4d10-a46a-e9e041da8eb3"},
			statusCode: http.StatusOK,
			responseBody: artistResponse{
				ID:       "0383dadf-2a4e-4d10-a46a-e9e041da8eb3",
				Name:     "Queen",
				LifeSpan: &lifeSpanJSON{Begin: "1970", Ended: &ended},
			},
			want: want{
				name:          "Queen",
				mbid:          "0383dadf-2a4e-4d10-a46a-e9e041da8eb3",
				activityEnded: true,
			},
		},
		{
			// @spec components/entity/artist/get-artist "Activity not ended"
			name:       "Activity not ended",
			args:       args{mbid: "c8e0a8b7-3a41-4a47-9b1d-6f9e0b3f3b4c"},
			statusCode: http.StatusOK,
			responseBody: artistResponse{
				ID:       "c8e0a8b7-3a41-4a47-9b1d-6f9e0b3f3b4c",
				Name:     "ELLEGARDEN",
				LifeSpan: &lifeSpanJSON{Begin: "1998"},
			},
			want: want{
				name:          "ELLEGARDEN",
				mbid:          "c8e0a8b7-3a41-4a47-9b1d-6f9e0b3f3b4c",
				activityEnded: false,
			},
		},
		{
			// @spec components/entity/artist/get-artist "Unknown MBID"
			name:       "Unknown MBID",
			args:       args{mbid: "non-existent"},
			statusCode: http.StatusNotFound,
			wantErr:    apperr.New(codes.NotFound, "musicbrainz api returned non-ok status: 404"),
		},
		{
			name:       "error - service unavailable (rate limit 503, retries exhausted)",
			args:       args{mbid: "test-mbid"},
			statusCode: http.StatusServiceUnavailable,
			wantErr:    apperr.New(codes.Unavailable, "musicbrainz api request failed"),
		},
		{
			name:       "error - too many requests (rate limit 429, retries exhausted)",
			args:       args{mbid: "test-mbid"},
			statusCode: http.StatusTooManyRequests,
			wantErr:    apperr.New(codes.Unavailable, "musicbrainz api request failed"),
		},
		{
			name:       "error - internal server error",
			args:       args{mbid: "test-mbid"},
			statusCode: http.StatusInternalServerError,
			wantErr:    apperr.New(codes.Unavailable, "musicbrainz api returned non-ok status: 500"),
		},
		{
			name:        "error - invalid JSON response",
			args:        args{mbid: "test-mbid"},
			statusCode:  http.StatusOK,
			invalidJSON: true,
			wantErr:     apperr.New(codes.Internal, "failed to decode musicbrainz response"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, fmt.Sprintf("/%s", tt.args.mbid), r.URL.Path)
				assert.Equal(t, "json", r.URL.Query().Get("fmt"))
				assert.Contains(t, r.Header.Get("User-Agent"), "LivertyMusic")

				w.WriteHeader(tt.statusCode)
				w.Header().Set("Content-Type", "application/json")

				if tt.invalidJSON {
					_, _ = w.Write([]byte("invalid json{"))
				} else if tt.responseBody != nil {
					_ = json.NewEncoder(w).Encode(tt.responseBody)
				}
			}))
			defer server.Close()

			client := musicbrainz.NewClient(server.Client(), testLogger(t))
			client.SetBaseURL(server.URL + "/")

			artist, err := client.GetArtist(context.Background(), tt.args.mbid)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, artist)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.want.name, artist.Name)
				assert.Equal(t, tt.want.mbid, artist.MBID)
				assert.Equal(t, tt.want.activityEnded, artist.ActivityEnded)
			}
		})
	}
}

// @spec components/entity/artist/get-artist "Catalog unreachable"
func TestClient_GetArtist_CatalogUnreachable(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.NotFoundHandler())
	baseURL := server.URL + "/"
	server.Close()

	client := musicbrainz.NewClient(server.Client(), testLogger(t))
	client.SetBaseURL(baseURL)

	artist, err := client.GetArtist(context.Background(), "a74b1b7f-71a5-4011-9441-d0b5e4122711")

	assert.ErrorIs(t, err, apperr.New(codes.Unavailable, "musicbrainz api request failed"))
	assert.Nil(t, artist)
}

func TestClient_SearchPlace(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		venueName    string
		adminArea    string
		statusCode   int
		responseBody any
		wantErr      error
		wantIDs      []string
		wantNames    []string
		invalidJSON  bool
	}{
		{
			// @spec components/entity/venue/search-place "Known venue"
			name:       "success - returns every place in order",
			venueName:  "Zepp Nagoya",
			adminArea:  "Aichi",
			statusCode: http.StatusOK,
			responseBody: placeSearchResponse{
				Places: []placeEntry{
					{ID: "a2e6e2c0-dead-beef-abcd-000000000001", Name: "Zepp Nagoya"},
					{ID: "a2e6e2c0-dead-beef-abcd-000000000002", Name: "Zepp Namba"},
				},
			},
			wantIDs:   []string{"a2e6e2c0-dead-beef-abcd-000000000001", "a2e6e2c0-dead-beef-abcd-000000000002"},
			wantNames: []string{"Zepp Nagoya", "Zepp Namba"},
		},
		{
			name:       "success - no admin_area",
			venueName:  "Nippon Budokan",
			adminArea:  "",
			statusCode: http.StatusOK,
			responseBody: placeSearchResponse{
				Places: []placeEntry{
					{ID: "bbbbbbbb-0000-0000-0000-000000000001", Name: "Nippon Budokan"},
				},
			},
			wantIDs:   []string{"bbbbbbbb-0000-0000-0000-000000000001"},
			wantNames: []string{"Nippon Budokan"},
		},
		{
			// @spec components/entity/venue/search-place "No match"
			name:         "no place - empty places list",
			venueName:    "Unknown Venue",
			adminArea:    "",
			statusCode:   http.StatusOK,
			responseBody: placeSearchResponse{},
			wantIDs:      []string{},
			wantNames:    []string{},
		},
		{
			name:       "error - service unavailable (retries exhausted)",
			venueName:  "Test Venue",
			adminArea:  "",
			statusCode: http.StatusServiceUnavailable,
			wantErr:    apperr.New(codes.Unavailable, "musicbrainz place search failed"),
		},
		{
			name:        "error - invalid JSON",
			venueName:   "Test Venue",
			adminArea:   "",
			statusCode:  http.StatusOK,
			invalidJSON: true,
			wantErr:     apperr.New(codes.Internal, "failed to decode musicbrainz place response"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Contains(t, r.Header.Get("User-Agent"), "LivertyMusic")
				assert.Equal(t, "json", r.URL.Query().Get("fmt"))

				w.WriteHeader(tt.statusCode)
				w.Header().Set("Content-Type", "application/json")

				if tt.invalidJSON {
					_, _ = w.Write([]byte("invalid json{"))
				} else if tt.responseBody != nil {
					_ = json.NewEncoder(w).Encode(tt.responseBody)
				}
			}))
			defer server.Close()

			client := musicbrainz.NewClient(server.Client(), testLogger(t))
			client.SetPlaceBaseURL(server.URL + "/")

			places, err := client.SearchPlace(context.Background(), tt.venueName, tt.adminArea)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, places)
				return
			}
			require.NoError(t, err)
			ids := make([]string, 0, len(places))
			names := make([]string, 0, len(places))
			for _, p := range places {
				ids = append(ids, p.ID)
				names = append(names, p.Name)
			}
			assert.Equal(t, tt.wantIDs, ids)
			assert.Equal(t, tt.wantNames, names)
		})
	}
}

func TestClient_SearchPlace_Coordinates(t *testing.T) {
	t.Parallel()

	ptrFloat := func(v float64) *float64 { return &v }

	tests := []struct {
		name     string
		response placeSearchResponse
		wantLat  *float64
		wantLng  *float64
	}{
		{
			name: "extracts valid coordinates",
			response: placeSearchResponse{
				Places: []placeEntry{
					{ID: "p1", Name: "Zepp Tokyo", Coordinates: placeCoordinates{Latitude: "35.6250", Longitude: "139.7756"}},
				},
			},
			wantLat: ptrFloat(35.6250),
			wantLng: ptrFloat(139.7756),
		},
		{
			name: "nil coordinates when both strings are empty",
			response: placeSearchResponse{
				Places: []placeEntry{
					{ID: "p2", Name: "Unknown", Coordinates: placeCoordinates{Latitude: "", Longitude: ""}},
				},
			},
			wantLat: nil,
			wantLng: nil,
		},
		{
			name: "nil coordinates when only latitude is present",
			response: placeSearchResponse{
				Places: []placeEntry{
					{ID: "p3", Name: "Partial", Coordinates: placeCoordinates{Latitude: "35.0", Longitude: ""}},
				},
			},
			wantLat: nil,
			wantLng: nil,
		},
		{
			name: "nil coordinates when zero-value struct",
			response: placeSearchResponse{
				Places: []placeEntry{
					{ID: "p4", Name: "NoCoords"},
				},
			},
			wantLat: nil,
			wantLng: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(tt.response)
			}))
			defer server.Close()

			c := musicbrainz.NewClient(server.Client(), testLogger(t))
			c.SetPlaceBaseURL(server.URL + "/")

			places, err := c.SearchPlace(context.Background(), "test", "")

			require.NoError(t, err)
			require.Len(t, places, 1)
			place := places[0]

			if tt.wantLat != nil {
				require.NotNil(t, place.Latitude)
				assert.InDelta(t, *tt.wantLat, *place.Latitude, 0.0001)
			} else {
				assert.Nil(t, place.Latitude)
			}

			if tt.wantLng != nil {
				require.NotNil(t, place.Longitude)
				assert.InDelta(t, *tt.wantLng, *place.Longitude, 0.0001)
			} else {
				assert.Nil(t, place.Longitude)
			}
		})
	}
}

func TestClient_GetArtist_ContextEnd(t *testing.T) {
	t.Parallel()

	// Both cases end the caller's context, once before the first attempt and
	// once while backoff.Retry waits out a Retry-After. backoff v6+ wraps the
	// context error in a *backoff.RetryError; the client must still report the
	// context's own code instead of Unavailable.
	tests := []struct {
		name    string
		newCtx  func(t *testing.T) context.Context
		wantErr error
	}{
		{
			name: "cancelled before the request maps to Canceled",
			newCtx: func(t *testing.T) context.Context {
				t.Helper()
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				return ctx
			},
			wantErr: apperr.ErrCanceled,
		},
		{
			name: "deadline during the Retry-After wait maps to DeadlineExceeded",
			newCtx: func(t *testing.T) context.Context {
				t.Helper()
				ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
				t.Cleanup(cancel)
				return ctx
			},
			wantErr: apperr.ErrDeadlineExceeded,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				// A long Retry-After keeps the retry loop waiting until the
				// context ends.
				w.Header().Set("Retry-After", "3600")
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			defer server.Close()

			client := musicbrainz.NewClient(server.Client(), testLogger(t))
			client.SetBaseURL(server.URL + "/")

			got, err := client.GetArtist(tt.newCtx(t), "test-mbid")

			assert.Nil(t, got)
			assert.ErrorIs(t, err, tt.wantErr)
		})
	}
}

func TestClient_ListOfficialSiteRelations(t *testing.T) {
	// Local types that mirror the unexported url-rels response shapes.
	type urlResource struct {
		Resource string `json:"resource"`
	}
	type urlRelation struct {
		Type         string      `json:"type"`
		SourceCredit string      `json:"source-credit"`
		Ended        bool        `json:"ended"`
		URL          urlResource `json:"url"`
	}
	type urlRelsResponse struct {
		ID        string        `json:"id"`
		Name      string        `json:"name"`
		Relations []urlRelation `json:"relations"`
	}

	type args struct {
		mbid string
	}
	tests := []struct {
		name         string
		args         args
		statusCode   int
		responseBody any
		invalidJSON  bool
		wantErr      error
		want         *entity.OfficialSiteRelations
	}{
		{
			name:       "success - returns every official homepage relation as stated",
			args:       args{mbid: "a74b1b7f-71a5-4011-9441-d0b5e4122711"},
			statusCode: http.StatusOK,
			responseBody: urlRelsResponse{
				ID:   "a74b1b7f-71a5-4011-9441-d0b5e4122711",
				Name: "Radiohead",
				Relations: []urlRelation{
					{
						Type:         "official homepage",
						SourceCredit: "",
						Ended:        false,
						URL:          urlResource{Resource: "https://www.radiohead.com"},
					},
					{
						Type:         "official homepage",
						SourceCredit: "Radiohead",
						Ended:        true,
						URL:          urlResource{Resource: "https://old.radiohead.com/"},
					},
				},
			},
			want: &entity.OfficialSiteRelations{
				ArtistName: "Radiohead",
				Relations: []entity.OfficialSiteRelation{
					{URL: "https://www.radiohead.com"},
					{URL: "https://old.radiohead.com/", SourceCredit: "Radiohead", Ended: true},
				},
			},
		},
		{
			// @spec components/entity/artist/resolve-official-site-url "No homepage link"
			name:       "no homepage link - relations of other types are left out",
			args:       args{mbid: "a74b1b7f-71a5-4011-9441-d0b5e4122711"},
			statusCode: http.StatusOK,
			responseBody: urlRelsResponse{
				ID:   "a74b1b7f-71a5-4011-9441-d0b5e4122711",
				Name: "Unknown Band",
				Relations: []urlRelation{
					{Type: "social network", URL: urlResource{Resource: "https://x.com/test"}},
				},
			},
			want: &entity.OfficialSiteRelations{ArtistName: "Unknown Band"},
		},
		{
			name:       "no relations - returns no relation without error",
			args:       args{mbid: "a74b1b7f-71a5-4011-9441-d0b5e4122711"},
			statusCode: http.StatusOK,
			responseBody: urlRelsResponse{
				ID:        "a74b1b7f-71a5-4011-9441-d0b5e4122711",
				Name:      "Unknown Band",
				Relations: []urlRelation{},
			},
			want: &entity.OfficialSiteRelations{ArtistName: "Unknown Band"},
		},
		{
			// @spec components/entity/artist/resolve-official-site-url "Catalog unreachable"
			name:       "error - HTTP 503 service unavailable",
			args:       args{mbid: "test-mbid"},
			statusCode: http.StatusServiceUnavailable,
			wantErr:    apperr.New(codes.Unavailable, "musicbrainz url-rels request failed"),
		},
		{
			// @spec components/entity/artist/resolve-official-site-url "MBID unknown to the catalog"
			name:       "error - HTTP 404 for an MBID the catalog does not know",
			args:       args{mbid: "00000000-0000-4000-8000-000000000000"},
			statusCode: http.StatusNotFound,
			wantErr:    apperr.New(codes.NotFound, "musicbrainz url-rels request failed"),
		},
		{
			name:        "error - invalid JSON response",
			args:        args{mbid: "test-mbid"},
			statusCode:  http.StatusOK,
			invalidJSON: true,
			wantErr:     apperr.New(codes.Internal, "failed to decode musicbrainz url-rels response"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Contains(t, r.URL.Query().Get("inc"), "url-rels")
				assert.Equal(t, "json", r.URL.Query().Get("fmt"))
				assert.Contains(t, r.Header.Get("User-Agent"), "LivertyMusic")

				w.WriteHeader(tt.statusCode)
				w.Header().Set("Content-Type", "application/json")

				if tt.invalidJSON {
					_, _ = w.Write([]byte("invalid json{"))
				} else if tt.responseBody != nil {
					_ = json.NewEncoder(w).Encode(tt.responseBody)
				}
			}))
			defer server.Close()

			client := musicbrainz.NewClient(server.Client(), testLogger(t))
			client.SetBaseURL(server.URL + "/")

			got, err := client.ListOfficialSiteRelations(context.Background(), tt.args.mbid)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			if len(tt.want.Relations) == 0 {
				assert.Empty(t, entity.SelectOfficialSite(*got), "no official site is picked")
			}
		})
	}
}

func TestClient_GetArtist_RetryOnServiceUnavailable(t *testing.T) {
	t.Parallel()

	t.Run("retries on 503 and succeeds", func(t *testing.T) {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(artistResponse{
				ID:   "a74b1b7f",
				Name: "Radiohead",
			})
		}))
		defer server.Close()

		client := musicbrainz.NewClient(server.Client(), testLogger(t))
		client.SetBaseURL(server.URL + "/")

		artist, err := client.GetArtist(context.Background(), "a74b1b7f")

		require.NoError(t, err)
		assert.Equal(t, "Radiohead", artist.Name)
		assert.Equal(t, int32(2), calls.Load())
	})
}

// @spec components/entity/artist/list-namesakes "No artist of that name"
func TestClient_ListNamesakes_NoMatch(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"count":1,"offset":0,"artists":[{"id":"a74b1b7f-71a5-4011-9441-d0b5e4122711","name":"Radiohead"}]}`))
	}))
	t.Cleanup(server.Close)
	client := musicbrainz.NewClient(server.Client(), testLogger(t))
	client.SetBaseURL(server.URL + "/")

	got, err := client.ListNamesakes(context.Background(), "Radio")

	require.NoError(t, err)
	assert.Empty(t, got)
}

// @spec components/entity/artist/list-namesakes "Catalog unreachable"
func TestClient_ListNamesakes_CatalogUnreachable(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.NotFoundHandler())
	baseURL := server.URL + "/"
	server.Close()

	client := musicbrainz.NewClient(server.Client(), testLogger(t))
	client.SetBaseURL(baseURL)

	got, err := client.ListNamesakes(context.Background(), "Penthouse")

	assert.ErrorIs(t, err, apperr.New(codes.Unavailable, "musicbrainz artist search failed"))
	assert.Nil(t, got)
}

// @spec components/entity/artist/search "Match without MBID"
func TestClient_Search_MatchWithoutMBID(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"count":1,"offset":0,"artists":[{"name":"Unknown Band"}]}`))
	}))
	t.Cleanup(server.Close)
	client := musicbrainz.NewClient(server.Client(), testLogger(t))
	client.SetBaseURL(server.URL + "/")

	got, err := client.Search(context.Background(), "Unknown Band")

	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "Unknown Band", got[0].Name)
	assert.Empty(t, got[0].MBID)
}

// @spec components/entity/artist/search "Catalog unreachable"
func TestClient_Search_CatalogUnreachable(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.NotFoundHandler())
	baseURL := server.URL + "/"
	server.Close()

	client := musicbrainz.NewClient(server.Client(), testLogger(t))
	client.SetBaseURL(baseURL)

	got, err := client.Search(context.Background(), "Vaundy")

	assert.ErrorIs(t, err, apperr.ErrUnavailable)
	assert.Nil(t, got)
}

// TestClient_Search_BusyAfterRetries covers MusicBrainz's 503 "The
// MusicBrainz web server is currently busy": it is retried, and still busy
// after the retries it is Unavailable.
func TestClient_Search_BusyAfterRetries(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	client := musicbrainz.NewClient(server.Client(), testLogger(t))
	client.SetBaseURL(server.URL + "/")

	got, err := client.Search(context.Background(), "Vaundy")

	assert.ErrorIs(t, err, apperr.ErrUnavailable)
	assert.Nil(t, got)
	assert.Greater(t, calls.Load(), int32(1), "a busy answer is retried")
}

// TestClient_Search_EscapesQuery checks that Lucene's syntax characters and
// operator words in a fan's query are searched for, not read as operators.
func TestClient_Search_EscapesQuery(t *testing.T) {
	t.Parallel()

	tests := []struct {
		query string
		want  string
	}{
		{query: `AC/DC: "Live" (1+1)!`, want: `AC\/DC\: \"Live\" \(1\+1\)\!`},
		// MusicBrainz reads "NOT WONK" as every artist but WONK, and "not
		// wonk" as the band NOT WONK (checked on 2026-12-02).
		{query: "NOT WONK", want: "not WONK"},
		{query: "OR", want: "or"},
		{query: "Perfume AND", want: "Perfume and"},
		{query: "NOT　WONK", want: "not　WONK"},
		{query: "OR\tWONK", want: "or\tWONK"},
		{query: "ORANGE RANGE", want: "ORANGE RANGE"},
		{query: "Andor", want: "Andor"},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			t.Parallel()
			var got string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.URL.Query().Get("query")
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"artists":[]}`))
			}))
			t.Cleanup(server.Close)
			client := musicbrainz.NewClient(server.Client(), testLogger(t))
			client.SetBaseURL(server.URL + "/")

			_, err := client.Search(context.Background(), tt.query)

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestClient_Search_BlankQuery checks that a query of white space only
// matches nothing without asking MusicBrainz.
func TestClient_Search_BlankQuery(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"artists":[]}`))
	}))
	t.Cleanup(server.Close)
	client := musicbrainz.NewClient(server.Client(), testLogger(t))
	client.SetBaseURL(server.URL + "/")

	got, err := client.Search(context.Background(), "   ")

	require.NoError(t, err)
	assert.NotNil(t, got)
	assert.Empty(t, got)
	assert.Zero(t, calls.Load())
}

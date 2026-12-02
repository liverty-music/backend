package musicbrainz_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/music/musicbrainz"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestClient_GetArtist_RecordedResponses reads artists from responses that
// MusicBrainz returned, not from JSON the test builds: a field the client
// reads under a name MusicBrainz does not use fails here, and the live API,
// which resets connections in CI, is not called.
//
// The files in testdata are the responses of
// `curl 'https://musicbrainz.org/ws/2/artist/<mbid>?inc=aliases&fmt=json'`,
// recorded on 2026-11-28 and indented.
func TestClient_GetArtist_RecordedResponses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		mbid          string
		wantName      string
		activityEnded bool
		// wantKnownNames, when set, are the known names the artist must have.
		wantKnownNames []string
	}{
		// @spec components/entity/artist/get-artist "Known MBID"
		{name: "Radiohead", mbid: "a74b1b7f-71a5-4011-9441-d0b5e4122711", wantName: "Radiohead"},
		// @spec components/entity/artist/get-artist "Activity not ended"
		{name: "UVERworld", mbid: "a107bff6-58da-4302-83ad-317e86a1811c", wantName: "UVERworld"},
		// @spec components/entity/artist/get-artist "Ended activity"
		{name: "The Beatles", mbid: "b10bbbfc-cf9e-42e0-be17-e2c3e1d2600d", wantName: "The Beatles", activityEnded: true},
		// @spec components/entity/artist/get-artist "Artist with aliases"
		{name: "Yorushika", mbid: "dfc6a151-3792-4695-8fda-f64723eaa788", wantName: "ヨルシカ", wantKnownNames: []string{"ヨルシカ", "yorushika"}},
		// @spec components/entity/artist/get-artist "Artist without aliases"
		{name: "Penthouse", mbid: "9604bb00-65c5-4b67-a174-c46c063ba794", wantName: "Penthouse", wantKnownNames: []string{"penthouse"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			body, err := os.ReadFile(filepath.Join("testdata", "artist-"+tt.mbid+".json"))
			require.NoError(t, err)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.TrimPrefix(r.URL.Path, "/") != tt.mbid || r.URL.Query().Get("inc") != "aliases" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			}))
			t.Cleanup(server.Close)
			client := musicbrainz.NewClient(server.Client(), testLogger(t))
			client.SetBaseURL(server.URL + "/")

			artist, err := client.GetArtist(context.Background(), tt.mbid)

			require.NoError(t, err)
			assert.Equal(t, tt.wantName, artist.Name)
			assert.Equal(t, tt.mbid, artist.MBID)
			assert.Equal(t, tt.activityEnded, artist.ActivityEnded)
			if tt.wantKnownNames != nil {
				assert.Equal(t, tt.wantKnownNames, artist.KnownNames)
			}
		})
	}
}

// TestClient_ListNamesakes_RecordedResponses reads namesakes from artist
// searches MusicBrainz answered. The files in testdata are the responses of
// `curl 'https://musicbrainz.org/ws/2/artist/?query=artist%3A%22<name>%22&limit=100&fmt=json'`
// (search-artist-*.json, recorded on 2026-11-28; search-artist-sid.json on
// 2026-11-30) and of the alias search
// `curl 'https://musicbrainz.org/ws/2/artist/?query=alias%3A%22<name>%22&limit=100&fmt=json'`
// (search-alias-*.json, recorded on 2026-11-30), indented. A case without an
// alias file is answered with no alias match.
func TestClient_ListNamesakes_RecordedResponses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		query     string
		file      string
		aliasFile string
		wantMBIDs []string
		check     func(t *testing.T, got []*entity.CatalogArtist)
	}{
		{
			// @spec components/entity/artist/list-namesakes "Two artists share the name"
			name:  "Penthouse",
			query: "Penthouse",
			file:  "search-artist-penthouse.json",
			wantMBIDs: []string{
				"c94eaf81-baae-465d-8197-9951c2ef52cd",
				"9604bb00-65c5-4b67-a174-c46c063ba794",
				"7ca3c12a-637c-4868-a986-a97e2212917c",
				"d0f7ee2a-2d4f-4c81-be7a-87d31ba24a79",
				"0a427acb-c9f4-4ba6-a043-4ca854134dc0",
			},
			check: func(t *testing.T, got []*entity.CatalogArtist) {
				uk, jp := got[0], got[1]
				assert.Equal(t, "Penthouse", uk.Name)
				require.NotNil(t, uk.Country)
				assert.Equal(t, "GB", *uk.Country)
				assert.Equal(t, &entity.ActivityDate{Year: 1995, Month: 10}, uk.Begin)
				assert.Equal(t, &entity.ActivityDate{Year: 2002, Month: 11}, uk.End)
				assert.True(t, uk.ActivityEnded)
				require.NotNil(t, uk.Disambiguation)
				assert.Contains(t, *uk.Disambiguation, "UK indie rock band")
				assert.Nil(t, uk.OfficialSiteURL, "ListNamesakes reads no official site")

				assert.Nil(t, jp.Country, "the catalog records no country for the Japanese band")
				assert.Equal(t, &entity.ActivityDate{Year: 2018}, jp.Begin)
				assert.Nil(t, jp.End)
				assert.False(t, jp.ActivityEnded)
				require.NotNil(t, jp.Disambiguation)
				assert.Equal(t, "Japanese city soul band", *jp.Disambiguation)

				belgian := got[3]
				assert.Nil(t, belgian.End, "the Belgian band has no end date")
				assert.True(t, belgian.ActivityEnded, "the catalog marks it ended without an end date")
			},
		},
		{
			// @spec components/entity/artist/list-namesakes "Different letter case"
			name:      "sumika",
			query:     "sumika",
			file:      "search-artist-sumika.json",
			wantMBIDs: []string{"bc731e96-0c06-4adf-b94b-ca636f48998a", "8cc2e134-28ed-4e8d-bb81-88fb94c35be6"},
			check: func(t *testing.T, got []*entity.CatalogArtist) {
				assert.Equal(t, "Sumika", got[1].Name, "an artist recorded as \"Sumika\" matches \"sumika\"")
			},
		},
		{
			// @spec components/entity/artist/list-namesakes "Similar name only"
			name:  "Ado",
			query: "Ado",
			file:  "search-artist-ado.json",
			check: func(t *testing.T, got []*entity.CatalogArtist) {
				require.NotEmpty(t, got)
				for _, a := range got {
					assert.True(t, strings.EqualFold(a.Name, "Ado"), "%q only resembles Ado", a.Name)
				}
				assert.Len(t, got, 6, "the recording has six artists named Ado or ADO among 40 results")
			},
		},
		{
			// @spec components/entity/artist/list-namesakes "Name recorded as an alias"
			name:      "Sid",
			query:     "Sid",
			file:      "search-artist-sid.json",
			aliasFile: "search-alias-sid.json",
			check: func(t *testing.T, got []*entity.CatalogArtist) {
				const jpBand, frenchDJ = "ec93e078-ef9c-4f0b-aab0-6eec009443dc", "941f8669-c238-4111-adc8-36c2ffd66480"
				index := make(map[string]int, len(got))
				for i, a := range got {
					index[a.MBID] = i
				}
				require.Contains(t, index, frenchDJ, "the French artist named Sid")
				require.Contains(t, index, jpBand, "シド, whose alias is SID")
				assert.Less(t, index[frenchDJ], index[jpBand], "those found by name come first")
				assert.Equal(t, "シド", got[index[jpBand]].Name)
				assert.Len(t, got, 24, "19 named Sid or SID, then 5 more with the alias")
				for _, a := range got[:19] {
					assert.True(t, strings.EqualFold(a.Name, "Sid"), "%q is found by name", a.Name)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			body, err := os.ReadFile(filepath.Join("testdata", tt.file))
			require.NoError(t, err)
			aliasBody := []byte(`{"count":0,"offset":0,"artists":[]}`)
			if tt.aliasFile != "" {
				aliasBody, err = os.ReadFile(filepath.Join("testdata", tt.aliasFile))
				require.NoError(t, err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var answer []byte
				switch r.URL.Query().Get("query") {
				case `artist:"` + tt.query + `"`:
					answer = body
				case `alias:"` + tt.query + `"`:
					answer = aliasBody
				default:
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(answer)
			}))
			t.Cleanup(server.Close)
			client := musicbrainz.NewClient(server.Client(), testLogger(t))
			client.SetBaseURL(server.URL + "/")

			got, err := client.ListNamesakes(context.Background(), tt.query)

			require.NoError(t, err)
			if tt.wantMBIDs != nil {
				mbids := make([]string, len(got))
				for i, a := range got {
					mbids[i] = a.MBID
				}
				assert.Equal(t, tt.wantMBIDs, mbids)
			}
			tt.check(t, got)
		})
	}
}

// TestClient_Search_RecordedResponses reads matches from artist searches
// MusicBrainz answered. The files in testdata are the responses of
// `curl 'https://musicbrainz.org/ws/2/artist/?query=<query>&limit=25&fmt=json'`,
// recorded on 2026-12-01 and indented.
func TestClient_Search_RecordedResponses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		query string
		file  string
		// wantFirst are the first matches, name and MBID, in the catalog's order.
		wantFirst []*entity.Artist
		wantLen   int
	}{
		{
			// @spec components/entity/artist/search "Matches found"
			name:  "name",
			query: "米津玄師",
			file:  "search-yonezu.json",
			wantFirst: []*entity.Artist{
				{Name: "米津玄師", MBID: "09d4a85c-4916-4b4e-bc96-c4cfcf371046"},
				{Name: "ハチ", MBID: "8e893bac-144c-4a04-a9d7-9068759a7eed"},
			},
			wantLen: 25,
		},
		{
			// An alias finds its artist: the query names no field.
			name:      "alias",
			query:     "よるしか",
			file:      "search-yorushika.json",
			wantFirst: []*entity.Artist{{Name: "ヨルシカ", MBID: "dfc6a151-3792-4695-8fda-f64723eaa788"}},
			wantLen:   2,
		},
		{
			// @spec components/entity/artist/search "No match"
			name:    "no match",
			query:   "zxqvwkjhgfdsazxq",
			file:    "search-nomatch.json",
			wantLen: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			body, err := os.ReadFile(filepath.Join("testdata", tt.file))
			require.NoError(t, err)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if q.Get("query") != tt.query || q.Get("limit") != "25" || q.Get("fmt") != "json" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			}))
			t.Cleanup(server.Close)
			client := musicbrainz.NewClient(server.Client(), testLogger(t))
			client.SetBaseURL(server.URL + "/")

			got, err := client.Search(context.Background(), tt.query)

			require.NoError(t, err)
			require.NotNil(t, got)
			require.Len(t, got, tt.wantLen)
			for i, want := range tt.wantFirst {
				assert.Equal(t, want.Name, got[i].Name)
				assert.Equal(t, want.MBID, got[i].MBID)
			}
		})
	}
}

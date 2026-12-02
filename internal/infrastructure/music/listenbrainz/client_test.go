package listenbrainz_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/music/listenbrainz"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// yonezu is 米津玄師's MBID. testdata/similar-<mbid>.json is Labs' answer
// for it, and similar-unknown.json its answer for an MBID it does not know:
// `curl 'https://labs.api.listenbrainz.org/similar-artists/json?artist_mbids=<mbid>&algorithm=session_based_days_7500_session_300_contribution_5_threshold_10_limit_100_filter_True_skip_30'`,
// recorded on 2026-12-01 and indented.
const yonezu = "09d4a85c-4916-4b4e-bc96-c4cfcf371046"

// namesake is an MBID other than an artist's listening MBID.
const namesake = "11111111-1111-4111-8111-111111111111"

func newClient(t *testing.T, handler http.HandlerFunc) interface {
	ListSimilar(ctx context.Context, artist *entity.Artist, limit int32) ([]*entity.Artist, error)
} {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	logger, err := logging.New()
	require.NoError(t, err)
	c := listenbrainz.NewClient(server.Client(), logger)
	c.SetBaseURL(server.URL)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// recorded answers with the recorded file of the asked MBID, and with the
// unknown-MBID answer for any other. asked records the MBIDs asked for.
func recorded(t *testing.T, asked *[]string) http.HandlerFunc {
	t.Helper()
	known, err := os.ReadFile(filepath.Join("testdata", "similar-"+yonezu+".json"))
	require.NoError(t, err)
	unknown, err := os.ReadFile(filepath.Join("testdata", "similar-unknown.json"))
	require.NoError(t, err)
	return func(w http.ResponseWriter, r *http.Request) {
		mbid := r.URL.Query().Get("artist_mbids")
		*asked = append(*asked, mbid)
		if r.URL.Query().Get("algorithm") == "" {
			http.Error(w, "no algorithm", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if mbid == yonezu {
			_, _ = w.Write(known)
			return
		}
		_, _ = w.Write(unknown)
	}
}

func TestClient_ListSimilar(t *testing.T) {
	t.Parallel()

	t.Run("Limit given", func(t *testing.T) {
		// @spec components/entity/artist/list-similar "Limit given"
		t.Parallel()
		var asked []string
		c := newClient(t, recorded(t, &asked))

		got, err := c.ListSimilar(context.Background(), entity.NewArtist("米津玄師", yonezu), 10)

		require.NoError(t, err)
		require.Len(t, got, 10)
		assert.Equal(t, "Aimer", got[0].Name, "Labs' order, highest score first")
		assert.Equal(t, "9388cee2-7d57-4598-905f-106019b267d3", got[0].MBID)
		assert.Equal(t, "YOASOBI", got[2].Name)
	})

	t.Run("No limit", func(t *testing.T) {
		// @spec components/entity/artist/list-similar "No limit"
		t.Parallel()
		var asked []string
		c := newClient(t, recorded(t, &asked))

		got, err := c.ListSimilar(context.Background(), entity.NewArtist("米津玄師", yonezu), 0)

		require.NoError(t, err)
		assert.Len(t, got, 100, "the dataset's default of 100 artists")
	})

	t.Run("No similar artists", func(t *testing.T) {
		// @spec components/entity/artist/list-similar "No similar artists"
		t.Parallel()
		c := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		})

		got, err := c.ListSimilar(context.Background(), entity.NewArtist("Quiet Band", yonezu), 10)

		require.NoError(t, err)
		assert.NotNil(t, got)
		assert.Empty(t, got)
	})

	t.Run("Corrected artist", func(t *testing.T) {
		// @spec components/entity/artist/list-similar "Corrected artist"
		t.Parallel()
		var asked []string
		c := newClient(t, recorded(t, &asked))
		artist := entity.NewArtist("米津玄師", yonezu)
		listening := namesake
		artist.ListeningMBID = &listening

		got, err := c.ListSimilar(context.Background(), artist, 10)

		require.NoError(t, err)
		assert.Equal(t, []string{yonezu}, asked, "asked by the corrected MBID, not the listening MBID")
		assert.Len(t, got, 10)
	})

	t.Run("Artist chosen among namesakes", func(t *testing.T) {
		// @spec components/entity/artist/list-similar "Artist chosen among namesakes"
		t.Parallel()
		var asked []string
		c := newClient(t, recorded(t, &asked))
		artist := entity.NewArtist("米津玄師", yonezu)
		artist.ListeningMBID = nil

		got, err := c.ListSimilar(context.Background(), artist, 10)

		require.NoError(t, err)
		assert.Equal(t, []string{yonezu}, asked)
		assert.Len(t, got, 10)
	})

	t.Run("Artist the service does not know", func(t *testing.T) {
		// @spec components/entity/artist/list-similar "Artist the service does not know"
		t.Parallel()
		var asked []string
		c := newClient(t, recorded(t, &asked))

		got, err := c.ListSimilar(context.Background(), entity.NewArtist("Nobody", namesake), 10)

		require.NoError(t, err)
		assert.NotNil(t, got)
		assert.Empty(t, got)
	})

	t.Run("Artist the service does not know, answered with 404", func(t *testing.T) {
		t.Parallel()
		c := newClient(t, http.NotFound)

		got, err := c.ListSimilar(context.Background(), entity.NewArtist("Nobody", namesake), 10)

		require.NoError(t, err)
		assert.Empty(t, got)
	})
}

func TestClient_ListSimilar_Failures(t *testing.T) {
	t.Parallel()

	t.Run("Catalog unreachable", func(t *testing.T) {
		// @spec components/entity/artist/list-similar "Catalog unreachable"
		t.Parallel()
		server := httptest.NewServer(http.NotFoundHandler())
		url := server.URL
		server.Close()
		logger, err := logging.New()
		require.NoError(t, err)
		c := listenbrainz.NewClient(server.Client(), logger)
		c.SetBaseURL(url)
		t.Cleanup(func() { _ = c.Close() })

		got, err := c.ListSimilar(context.Background(), entity.NewArtist("米津玄師", yonezu), 10)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.Nil(t, got)
	})

	t.Run("Answer that is not data", func(t *testing.T) {
		// @spec components/entity/artist/list-similar "Answer that is not data"
		t.Parallel()
		c := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<!DOCTYPE html><html><head><title>Verifying your browser</title></head><body></body></html>`))
		})

		got, err := c.ListSimilar(context.Background(), entity.NewArtist("米津玄師", yonezu), 10)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.Nil(t, got)
	})

	t.Run("busy after one retry", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		c := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
		})

		got, err := c.ListSimilar(context.Background(), entity.NewArtist("米津玄師", yonezu), 10)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.Nil(t, got)
		assert.Equal(t, int32(2), calls.Load(), "retried once")
	})

	t.Run("server error after one retry", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		c := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		})

		_, err := c.ListSimilar(context.Background(), entity.NewArtist("米津玄師", yonezu), 10)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.Equal(t, int32(2), calls.Load(), "retried once")
	})

	t.Run("other error status is not NotFound", func(t *testing.T) {
		t.Parallel()
		c := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
		})

		_, err := c.ListSimilar(context.Background(), entity.NewArtist("米津玄師", yonezu), 10)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}

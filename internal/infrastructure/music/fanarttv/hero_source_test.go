package fanarttv_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/music/fanarttv"
	"github.com/liverty-music/backend/internal/testutil/unreachable"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newHeroSourceFor returns a source that treats the TLS test server as the
// image host, and the server's address.
func newHeroSourceFor(t *testing.T, handler http.Handler, timeout time.Duration) (*fanarttv.HeroSource, *httptest.Server) {
	t.Helper()
	ts := httptest.NewTLSServer(handler)
	t.Cleanup(ts.Close)
	u, err := url.Parse(ts.URL)
	require.NoError(t, err)
	return fanarttv.NewHeroSourceForTest(ts.Client().Transport, u.Host, timeout), ts
}

func TestHeroSource_FetchOriginal(t *testing.T) {
	t.Parallel()

	original := bytes.Repeat([]byte{0xFF}, 560*1024)

	t.Run("returns the original from the image host", func(t *testing.T) {
		t.Parallel()
		src, ts := newHeroSourceFor(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(original)
		}), time.Second*5)

		got, skip, err := src.FetchOriginal(context.Background(), ts.URL+"/fanart/music/x/artistbackground/10361.jpg")

		require.NoError(t, err)
		assert.Equal(t, entity.ArtistHeroSkipNone, skip)
		assert.Equal(t, original, got)
	})

	t.Run("accepts a body of exactly 10 MB", func(t *testing.T) {
		t.Parallel()
		exact := bytes.Repeat([]byte{1}, 10<<20)
		src, ts := newHeroSourceFor(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(exact)
		}), time.Second*10)

		got, skip, err := src.FetchOriginal(context.Background(), ts.URL+"/a.jpg")

		require.NoError(t, err)
		assert.Equal(t, entity.ArtistHeroSkipNone, skip)
		assert.Len(t, got, 10<<20)
	})

	t.Run("skips a body of 11 MB", func(t *testing.T) {
		t.Parallel()
		big := bytes.Repeat([]byte{1}, 11<<20)
		src, ts := newHeroSourceFor(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			// Chunked, so the size is known only by reading.
			w.Header().Set("Transfer-Encoding", "chunked")
			_, _ = w.Write(big)
		}), time.Second*10)

		got, skip, err := src.FetchOriginal(context.Background(), ts.URL+"/a.jpg")

		require.NoError(t, err)
		assert.Equal(t, entity.ArtistHeroSkipTooLarge, skip)
		assert.Nil(t, got)
	})

	t.Run("skips an address on another host without a request", func(t *testing.T) {
		t.Parallel()
		requests := 0
		src, ts := newHeroSourceFor(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }), time.Second)
		for _, addr := range []string{
			"https://example.com/a.jpg",
			"https://assets.fanart.tv.evil.example/a.jpg",
			"https://" + "assets.fanart.tv@example.com/a.jpg",
			"http://" + ts.Listener.Addr().String() + "/a.jpg", // right host, not HTTPS
			"//example.com/a.jpg",
			"::not a url",
			"",
		} {
			got, skip, err := src.FetchOriginal(context.Background(), addr)

			require.NoError(t, err, addr)
			assert.Equal(t, entity.ArtistHeroSkipOtherHost, skip, addr)
			assert.Nil(t, got, addr)
		}
		assert.Zero(t, requests)
	})

	t.Run("skips a redirect to another host and one to the same host", func(t *testing.T) {
		t.Parallel()
		targetHits := 0
		mux := http.NewServeMux()
		mux.HandleFunc("/other", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://example.com/a.jpg", http.StatusMovedPermanently)
		})
		mux.HandleFunc("/same", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/target", http.StatusFound)
		})
		mux.HandleFunc("/target", func(w http.ResponseWriter, _ *http.Request) {
			targetHits++
			_, _ = w.Write(original)
		})
		src, ts := newHeroSourceFor(t, mux, time.Second*5)

		for _, path := range []string{"/other", "/same"} {
			got, skip, err := src.FetchOriginal(context.Background(), ts.URL+path)

			require.NoError(t, err, path)
			assert.Equal(t, entity.ArtistHeroSkipRedirect, skip, path)
			assert.Nil(t, got, path)
		}
		assert.Zero(t, targetHits, "a redirect is not followed")
	})

	t.Run("skips 404 and 410 as gone", func(t *testing.T) {
		t.Parallel()
		for _, status := range []int{http.StatusNotFound, http.StatusGone} {
			src, ts := newHeroSourceFor(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			}), time.Second*5)

			got, skip, err := src.FetchOriginal(context.Background(), ts.URL+"/a.jpg")

			require.NoError(t, err, status)
			assert.Equal(t, entity.ArtistHeroSkipGone, skip, status)
			assert.Nil(t, got, status)
		}
	})

	t.Run("fails with Unavailable for 429, 403 and 500", func(t *testing.T) {
		t.Parallel()
		for _, status := range []int{http.StatusTooManyRequests, http.StatusForbidden, http.StatusInternalServerError} {
			src, ts := newHeroSourceFor(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			}), time.Second*5)

			_, _, err := src.FetchOriginal(context.Background(), ts.URL+"/a.jpg")

			assert.ErrorIs(t, err, apperr.ErrUnavailable, status)
		}
	})

	t.Run("fails with Unavailable when the host does not answer in time", func(t *testing.T) {
		t.Parallel()
		release := make(chan struct{})
		src, ts := newHeroSourceFor(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			<-release
		}), 100*time.Millisecond)
		// Registered after the server's Close, so it runs before it: Close
		// waits for the blocked handler.
		t.Cleanup(func() { close(release) })

		_, _, err := src.FetchOriginal(context.Background(), ts.URL+"/a.jpg")

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("fails with Unavailable when the host cannot be reached", func(t *testing.T) {
		t.Parallel()
		host := unreachable.Host(t)
		src := fanarttv.NewHeroSourceForTest(http.DefaultTransport, host, time.Second*5)

		_, _, err := src.FetchOriginal(context.Background(), "https://"+host+"/a.jpg")

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}

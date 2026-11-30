package wikidata_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/wikidata"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	lisaJP    = "85d76093-9865-4605-97fa-8c910929d366" // LiSA
	lisaBP    = "30aeb57f-bb16-47fa-86ca-79fc57b4d12c" // BLACKPINK's Lisa
	lisaIT    = "fde67432-278f-4a41-9e2f-0d1b35d8a3dc" // an Italian singer, an entry without Japanese text
	lisaDE    = "e413ae3e-0c69-4bc6-b16b-aa7491350652" // a German act no entry is linked to
	userAgent = "LivertyMusic/1.0.0 ( https://liverty-music.app )"
)

func newClient(t *testing.T, handler http.HandlerFunc) *wikidata.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	logger, err := logging.New()
	require.NoError(t, err)
	client := wikidata.NewClient(server.Client(), logger)
	client.SetEndpoint(server.URL)
	return client
}

// queriedMBIDs returns the MBIDs in the VALUES clause of a query request.
func queriedMBIDs(t *testing.T, r *http.Request) []string {
	t.Helper()
	require.NoError(t, r.ParseForm())
	query := r.PostForm.Get("query")
	start := strings.Index(query, "VALUES ?mbid {")
	require.GreaterOrEqual(t, start, 0, "the query names its MBIDs")
	end := strings.Index(query[start:], "}")
	var mbids []string
	for f := range strings.FieldsSeq(query[start+len("VALUES ?mbid {") : start+end]) {
		mbids = append(mbids, strings.Trim(f, `"`))
	}
	return mbids
}

// TestClient_DescribeNamesakes_RecordedResponse reads a response the Wikidata
// Query Service returned, not JSON the test builds. testdata/describe-lisa.json
// is the answer to the query DescribeNamesakes sends for the four MBIDs below,
// recorded on 2026-11-30 with
// `curl -H 'Accept: application/sparql-results+json' --data-urlencode query@<query> https://query.wikidata.org/sparql`.
func TestClient_DescribeNamesakes_RecordedResponse(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile(filepath.Join("testdata", "describe-lisa.json"))
	require.NoError(t, err)
	client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, userAgent, r.Header.Get("User-Agent"), "names the application and a contact URL")
		assert.Equal(t, []string{lisaJP, lisaBP, lisaIT, lisaDE}, queriedMBIDs(t, r))
		w.Header().Set("Content-Type", "application/sparql-results+json")
		_, _ = w.Write(body)
	})

	got, err := client.DescribeNamesakes(context.Background(), []string{lisaJP, lisaBP, lisaIT, lisaDE})

	require.NoError(t, err)
	byMBID := make(map[string]*entity.NamesakeDescription, len(got))
	for _, d := range got {
		byMBID[d.MBID] = d
	}

	// @spec components/entity/artist/describe-namesakes "Two known namesakes and an unknown one"
	t.Run("Two known namesakes and an unknown one", func(t *testing.T) {
		t.Parallel()
		require.Contains(t, byMBID, lisaJP)
		assert.Equal(t, new("LiSA"), byMBID[lisaJP].LocalName)
		assert.Equal(t, new("日本の歌手"), byMBID[lisaJP].Description)
		require.Contains(t, byMBID, lisaBP)
		assert.Equal(t, new("リサ"), byMBID[lisaBP].LocalName)
		require.NotNil(t, byMBID[lisaBP].Description)
		assert.Contains(t, *byMBID[lisaBP].Description, "BLACKPINKのメンバー")
		assert.NotContains(t, byMBID, lisaDE, "an MBID no entry is linked to is left out")
	})

	// @spec components/entity/artist/describe-namesakes "Entry without Japanese text"
	t.Run("Entry without Japanese text", func(t *testing.T) {
		t.Parallel()
		require.Contains(t, byMBID, lisaIT)
		assert.Nil(t, byMBID[lisaIT].LocalName)
		assert.Nil(t, byMBID[lisaIT].Description)
	})
}

// @spec components/entity/artist/describe-namesakes "No MBID given"
func TestClient_DescribeNamesakes_NoMBID(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	client := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	})

	got, err := client.DescribeNamesakes(context.Background(), nil)

	require.NoError(t, err)
	assert.Empty(t, got)
	assert.Zero(t, calls.Load(), "nothing is asked")
}

func TestClient_DescribeNamesakes_FiftyPerQuery(t *testing.T) {
	t.Parallel()
	var sizes []int
	var calls atomic.Int32
	client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		mbids := queriedMBIDs(t, r)
		sizes = append(sizes, len(mbids))
		// Every queried MBID has an entry.
		var b strings.Builder
		b.WriteString(`{"results":{"bindings":[`)
		for i, m := range mbids {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"mbid":{"type":"literal","value":%q}}`, m)
		}
		b.WriteString(`]}}`)
		_, _ = w.Write([]byte(b.String()))
	})
	mbids := make([]string, 51)
	for i := range mbids {
		mbids[i] = fmt.Sprintf("00000000-0000-0000-0000-%012d", i)
	}

	got, err := client.DescribeNamesakes(context.Background(), mbids)

	require.NoError(t, err)
	assert.Len(t, got, 51, "every given MBID is described")
	assert.Equal(t, int32(2), calls.Load())
	assert.Equal(t, []int{50, 1}, sizes)
}

func TestClient_DescribeNamesakes_MalformedMBIDIsNotQueried(t *testing.T) {
	t.Parallel()
	client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, []string{lisaJP}, queriedMBIDs(t, r))
		_, _ = w.Write([]byte(`{"results":{"bindings":[]}}`))
	})

	_, err := client.DescribeNamesakes(context.Background(), []string{lisaJP, `x" } ?s ?p ?o . { "`})

	require.NoError(t, err)
}

func TestClient_DescribeNamesakes_Failures(t *testing.T) {
	t.Parallel()

	// @spec components/entity/artist/describe-namesakes "Knowledge base unreachable"
	t.Run("Knowledge base unreachable", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.NotFoundHandler())
		url := server.URL
		server.Close()
		logger, err := logging.New()
		require.NoError(t, err)
		client := wikidata.NewClient(server.Client(), logger)
		client.SetEndpoint(url)

		_, err = client.DescribeNamesakes(context.Background(), []string{lisaJP})

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("server error", func(t *testing.T) {
		t.Parallel()
		client := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		})

		_, err := client.DescribeNamesakes(context.Background(), []string{lisaJP})

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("throttled", func(t *testing.T) {
		t.Parallel()
		client := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
		})

		_, err := client.DescribeNamesakes(context.Background(), []string{lisaJP})

		assert.ErrorIs(t, err, apperr.ErrUnavailable, "asking again later answers")
	})

	t.Run("query refused", func(t *testing.T) {
		t.Parallel()
		client := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
		})

		_, err := client.DescribeNamesakes(context.Background(), []string{lisaJP})

		assert.ErrorIs(t, err, apperr.ErrInternal)
	})

	t.Run("no answer in time", func(t *testing.T) {
		t.Parallel()
		client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
			// Answer only after the client gave up, so the server can close.
			select {
			case <-r.Context().Done():
			case <-time.After(time.Second):
			}
		})
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		_, err := client.DescribeNamesakes(ctx, []string{lisaJP})

		assert.ErrorIs(t, err, apperr.ErrDeadlineExceeded)
	})
}

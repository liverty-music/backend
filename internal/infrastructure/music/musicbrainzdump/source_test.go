package musicbrainzdump_test

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/infrastructure/music/musicbrainzdump"
	"github.com/liverty-music/backend/internal/testutil/unreachable"
)

// row joins the columns of a dump row with tabs.
func row(cols ...string) string { return strings.Join(cols, "\t") }

// pad returns the row's columns followed by "\N" up to n columns.
func pad(n int, cols ...string) string {
	for len(cols) < n {
		cols = append(cols, `\N`)
	}
	return row(cols...)
}

// tarBZ2 builds an mbdump.tar.bz2 of the members (name to content) in the
// order given, compressed with the bzip2 program.
func tarBZ2(t *testing.T, members [][2]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, m := range members {
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: m[0], Mode: 0o644, Size: int64(len(m[1]))}))
		_, err := tw.Write([]byte(m[1]))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())

	path, err := exec.LookPath("bzip2")
	require.NoError(t, err, "the tests compress their fixture with the bzip2 program")
	cmd := exec.Command(path, "-c")
	cmd.Stdin = &buf
	var out bytes.Buffer
	cmd.Stdout = &out
	require.NoError(t, cmd.Run())
	return out.Bytes()
}

func sumOf(archive []byte) string {
	sum := sha256.Sum256(archive)
	return hex.EncodeToString(sum[:])
}

func newLogger(t *testing.T) *logging.Logger {
	t.Helper()
	logger, err := logging.New()
	require.NoError(t, err)
	return logger
}

// publishing describes a fake download site: the dump directories it lists,
// each with its checksum list or without.
type publishing struct {
	latest string
	// complete maps a dump directory to its archive; a directory whose archive
	// is nil is listed without its checksum list.
	dirs map[string][]byte
}

func (p publishing) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/fullexport/LATEST", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintln(w, p.latest)
	})
	mux.HandleFunc("/fullexport/{$}", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `<html><body><a href="../">../</a>`)
		for dir := range p.dirs {
			_, _ = fmt.Fprintf(w, `<a href="%s/">%s/</a>`, dir, dir)
		}
		_, _ = fmt.Fprint(w, `<a href="LATEST">LATEST</a></body></html>`)
	})
	mux.HandleFunc("/fullexport/{dir}/SHA256SUMS", func(w http.ResponseWriter, r *http.Request) {
		archive, ok := p.dirs[r.PathValue("dir")]
		if !ok || archive == nil {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprintf(w, "%s *mbdump-derived.tar.bz2\n%s *mbdump.tar.bz2\n", strings.Repeat("0", 64), sumOf(archive))
	})
	mux.HandleFunc("/fullexport/{dir}/mbdump.tar.bz2", func(w http.ResponseWriter, r *http.Request) {
		archive := p.dirs[r.PathValue("dir")]
		if archive == nil {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(archive)
	})
	return mux
}

func newSource(t *testing.T, h http.Handler) *musicbrainzdump.Source {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return musicbrainzdump.NewSource(srv.URL+"/fullexport/", srv.Client(), newLogger(t))
}

func TestSource_GetPublishedDump(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	archive := []byte("an archive")

	// @spec components/entity/catalog-artist/get-published-dump "New dump published"
	t.Run("New dump published", func(t *testing.T) {
		t.Parallel()
		src := newSource(t, publishing{latest: "20261202-002233", dirs: map[string][]byte{
			"20261128-002205": archive, "20261202-002233": archive,
		}}.handler())

		got, err := src.GetPublishedDump(ctx)

		require.NoError(t, err)
		assert.Equal(t, "20261202-002233", got)
	})

	// @spec components/entity/catalog-artist/get-published-dump "Dump still being published"
	t.Run("Dump still being published", func(t *testing.T) {
		t.Parallel()
		src := newSource(t, publishing{latest: "20261205-002301", dirs: map[string][]byte{
			"20261128-002205": archive, "20261202-002233": archive, "20261205-002301": nil,
		}}.handler())

		got, err := src.GetPublishedDump(ctx)

		require.NoError(t, err)
		assert.Equal(t, "20261202-002233", got)
	})

	t.Run("No complete dump", func(t *testing.T) {
		t.Parallel()
		src := newSource(t, publishing{latest: "20261205-002301", dirs: map[string][]byte{"20261205-002301": nil}}.handler())

		_, err := src.GetPublishedDump(ctx)

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("Server error", func(t *testing.T) {
		t.Parallel()
		src := newSource(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "busy", http.StatusServiceUnavailable)
		}))

		_, err := src.GetPublishedDump(ctx)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	// @spec components/entity/catalog-artist/get-published-dump "Download site unreachable"
	t.Run("Download site unreachable", func(t *testing.T) {
		t.Parallel()
		src := musicbrainzdump.NewSource(unreachable.URL(t)+"/fullexport/", nil, newLogger(t))

		_, err := src.GetPublishedDump(ctx)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	// @spec components/entity/catalog-artist/get-published-dump "Download site unreachable"
	t.Run("Download site unreachable/it never answers", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			srv := httptest.NewTestServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				<-r.Context().Done()
			}))
			src := musicbrainzdump.NewSource(srv.URL+"/fullexport/", srv.Client(), newLogger(t))

			_, err := src.GetPublishedDump(t.Context())

			assert.ErrorIs(t, err, apperr.ErrUnavailable)
		})
	})
}

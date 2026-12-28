package listenbrainzdump_test

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/music/listenbrainzdump"
	"github.com/liverty-music/backend/internal/testutil/unreachable"
)

const (
	dumpID = "20261215-000003"

	artistA = "c24b47a1-2f52-44f3-a3c6-374dca844731"
	artistB = "1c70a3fc-fa3c-4be1-8b55-c3192db8a884"
	artistC = "a8b39181-6939-451e-9641-2db231b73706"
)

// statisticsName is where the all-time artist statistics are in the archive.
const statisticsName = "listenbrainz-statistics-dump-" + dumpID + "/lbdump/statistics/artists_all_time.jsonl"

// entry is one artist of a statistics line.
func entry(mbid, name string, count int) string {
	m := ""
	if mbid != "" {
		m = fmt.Sprintf(`,"artist_mbid":%q`, mbid)
	}
	return fmt.Sprintf(`{"listen_count":%d,"artist_name":%q%s}`, count, name, m)
}

// line is the statistics line of one listener.
func line(user int, entries ...string) string {
	return fmt.Sprintf(`{"user_id":%d,"data":[%s],"from_ts":0,"to_ts":1,"count":%d,"last_updated":2}`,
		user, strings.Join(entries, ","), len(entries))
}

// member is one file of an archive.
type member struct {
	name, content string
}

// archive builds a tar.zst of the members in the order given.
func archive(t *testing.T, members ...member) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	require.NoError(t, err)
	tw := tar.NewWriter(zw)
	for _, m := range members {
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: m.name, Mode: 0o644, Size: int64(len(m.content)), Typeflag: tar.TypeReg}))
		_, err := tw.Write([]byte(m.content))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

// statisticsArchive is an archive holding the lines as its all-time artist
// statistics.
func statisticsArchive(t *testing.T, lines ...string) []byte {
	t.Helper()
	return archive(t,
		member{"listenbrainz-statistics-dump-" + dumpID + "/SCHEMA_SEQUENCE", "9"},
		member{statisticsName, strings.Join(lines, "\n") + "\n"},
	)
}

func newLogger(t *testing.T) *logging.Logger {
	t.Helper()
	logger, err := logging.New()
	require.NoError(t, err)
	return logger
}

// dirName is the directory of a dump on the site, with its sequence number.
func dirName(id string) string { return "listenbrainz-dump-2852-" + id + "-full" }

// site serves the download site of siteHandler and returns its base URL.
func site(t *testing.T, complete map[string]bool, serve http.HandlerFunc) string {
	t.Helper()
	server := httptest.NewServer(siteHandler(complete, serve))
	t.Cleanup(server.Close)
	return server.URL + "/fullexport/"
}

// siteHandler is a download site: the index and, for each dump, its directory
// listing, with the checksum of the statistics when the dump is complete.
// serve answers a request for a statistics archive.
func siteHandler(complete map[string]bool, serve http.HandlerFunc) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/fullexport/{$}", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `<html><body><a href="../">../</a>`)
		ids := make([]string, 0, len(complete))
		for id := range complete {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, id := range ids {
			_, _ = fmt.Fprintf(w, `<a href="%s/">%s/</a>`, dirName(id), dirName(id))
		}
		_, _ = fmt.Fprint(w, `</body></html>`)
	})
	for id, done := range complete {
		mux.HandleFunc("/fullexport/"+dirName(id)+"/{$}", func(w http.ResponseWriter, _ *http.Request) {
			name := "listenbrainz-statistics-dump-" + id + ".tar.zst"
			_, _ = fmt.Fprintf(w, `<html><body><a href="../">../</a><a href="%s">%s</a>`, name, name)
			if done {
				_, _ = fmt.Fprintf(w, `<a href="%s.sha256">%s.sha256</a>`, name, name)
			}
			_, _ = fmt.Fprint(w, `</body></html>`)
		})
		if serve != nil {
			mux.HandleFunc("/fullexport/"+dirName(id)+"/listenbrainz-statistics-dump-"+id+".tar.zst", serve)
		}
	}
	return mux
}

// serving answers with the bytes of an archive.
func serving(body []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }
}

// read reads the dump of a site that serves the archive.
func read(t *testing.T, body []byte) (*entity.ListeningDump, error) {
	t.Helper()
	url := site(t, map[string]bool{dumpID: true}, serving(body))
	return listenbrainzdump.NewSource(url, nil, newLogger(t)).ReadListeningDump(context.Background(), dumpID)
}

// played returns the listeners of the dump with their artists by MBID.
func played(dump *entity.ListeningDump) [][]string {
	listeners := make([][]string, len(dump.Listeners))
	for i, plays := range dump.Listeners {
		listeners[i] = []string{}
		for _, p := range plays {
			listeners[i] = append(listeners[i], fmt.Sprintf("%s:%d", dump.ArtistMBIDs[p.Artist], p.Plays))
		}
	}
	return listeners
}

func TestSource_GetPublishedListeningDump(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	get := func(t *testing.T, url string) (string, error) {
		t.Helper()
		return listenbrainzdump.NewSource(url, nil, newLogger(t)).GetPublishedListeningDump(ctx)
	}

	// @spec components/entity/artist/get-published-listening-dump "New dump published"
	t.Run("New dump published", func(t *testing.T) {
		t.Parallel()
		id, err := get(t, site(t, map[string]bool{"20261115-000003": true, dumpID: true}, nil))

		require.NoError(t, err)
		assert.Equal(t, dumpID, id)
	})

	// @spec components/entity/artist/get-published-listening-dump "Dump still being published"
	t.Run("Dump still being published", func(t *testing.T) {
		t.Parallel()
		id, err := get(t, site(t, map[string]bool{dumpID: true, "20270101-000003": false}, nil))

		require.NoError(t, err)
		assert.Equal(t, dumpID, id)
	})

	// @spec components/entity/artist/get-published-listening-dump "Download site unreachable"
	t.Run("Download site unreachable", func(t *testing.T) {
		t.Parallel()
		_, err := get(t, unreachable.URL(t)+"/fullexport/")

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("a server error", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(server.Close)

		_, err := get(t, server.URL+"/fullexport/")

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("a site that does not answer", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			server := httptest.NewTestServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				<-r.Context().Done()
			}))
			source := listenbrainzdump.NewSource(server.URL+"/fullexport/", server.Client(), newLogger(t))

			_, err := source.GetPublishedListeningDump(t.Context())

			assert.ErrorIs(t, err, apperr.ErrUnavailable)
		})
	})

	// @spec components/entity/artist/get-published-listening-dump "No complete dump"
	t.Run("No complete dump", func(t *testing.T) {
		t.Parallel()
		_, err := get(t, site(t, map[string]bool{dumpID: false}, nil))

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func TestSource_ReadListeningDump(t *testing.T) {
	t.Parallel()

	// @spec components/entity/artist/read-listening-dump "Listener with plays"
	t.Run("Listener with plays", func(t *testing.T) {
		t.Parallel()
		dump, err := read(t, statisticsArchive(t,
			line(1, entry(artistA, "A", 40), entry(artistB, "B", 120)),
			line(2, entry(artistB, "B", 7)),
		))

		require.NoError(t, err)
		assert.Equal(t, dumpID, dump.ID)
		assert.Equal(t, [][]string{{artistB + ":120", artistA + ":40"}, {artistB + ":7"}}, played(dump))
		assert.ElementsMatch(t, []string{artistA, artistB}, dump.ArtistMBIDs)
	})

	// @spec components/entity/artist/read-listening-dump "Entry without an MBID"
	t.Run("Entry without an MBID", func(t *testing.T) {
		t.Parallel()
		dump, err := read(t, statisticsArchive(t,
			line(1, entry("", "Unknown", 500), entry(artistA, "A", 40)),
			line(2, entry("", "Unknown", 3)),
			`{"user_id":3,"data":[{"listen_count":9,"artist_name":"Nameless","artist_mbid":null}]}`,
		))

		require.NoError(t, err)
		assert.Equal(t, [][]string{{artistA + ":40"}, {}, {}}, played(dump),
			"a listener without a matched artist is still a listener")
	})

	// @spec components/entity/artist/read-listening-dump "Artist named twice"
	t.Run("Artist named twice", func(t *testing.T) {
		t.Parallel()
		dump, err := read(t, statisticsArchive(t,
			line(1, entry(artistA, "A", 4), entry(artistB, "B", 4), entry(strings.ToUpper(artistB), "B (feat.)", 3), entry(artistC, "C", 1)),
			line(2, entry(artistB, "B", 2)),
		))

		require.NoError(t, err)
		assert.Equal(t, [][]string{{artistB + ":7", artistA + ":4", artistC + ":1"}, {artistB + ":2"}}, played(dump))
		assert.Len(t, dump.ArtistMBIDs, 3)
	})

	t.Run("a line longer than the read buffer", func(t *testing.T) {
		t.Parallel()
		long := entry(artistB, strings.Repeat("x", 3<<20), 5)
		dump, err := read(t, statisticsArchive(t, line(1, long), line(2, entry(artistA, "A", 6))))

		require.NoError(t, err)
		assert.Equal(t, [][]string{{artistB + ":5"}, {artistA + ":6"}}, played(dump))
	})

	t.Run("the last line without a line break", func(t *testing.T) {
		t.Parallel()
		dump, err := read(t, archive(t, member{statisticsName, line(1, entry(artistA, "A", 6))}))

		require.NoError(t, err)
		assert.Equal(t, [][]string{{artistA + ":6"}}, played(dump))
	})

	// @spec components/entity/artist/read-listening-dump "Statistics in another form"
	t.Run("Statistics in another form", func(t *testing.T) {
		t.Parallel()
		good := line(1, entry(artistA, "A", 6))
		for name, body := range map[string][]byte{
			"missing":                       archive(t, member{"listenbrainz-statistics-dump-" + dumpID + "/lbdump/statistics/artists_week.jsonl", good}),
			"not JSON":                      statisticsArchive(t, good, "user 2 played nothing"),
			"no data":                       statisticsArchive(t, good, `{"user_id":2,"artists":[]}`),
			"data is null":                  statisticsArchive(t, good, `{"user_id":2,"data":null}`),
			"no listen_count":               statisticsArchive(t, good, `{"user_id":2,"data":[{"artist_mbid":"`+artistA+`","plays":3}]}`),
			"an MBID that is not a UUID":    statisticsArchive(t, good, line(2, entry("the-hiatus", "HIATUS", 3))),
			"no entry with an MBID":         statisticsArchive(t, line(1, entry("", "A", 6))),
			"no listener":                   archive(t, member{statisticsName, ""}),
			"not a zstd stream":             []byte("<html>moved</html>"),
			"not a tar archive inside zstd": compressed(t, []byte(strings.Repeat("x", 2048))),
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				_, err := read(t, body)

				assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
			})
		}
	})

	// @spec components/entity/artist/read-listening-dump "Download interrupted"
	t.Run("Download interrupted", func(t *testing.T) {
		t.Parallel()
		body := largeArchive(t)
		for name, serve := range map[string]http.HandlerFunc{
			// The connection closes before the announced length arrives.
			"connection closed": func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", fmt.Sprint(len(body)))
				_, _ = w.Write(body[:len(body)/2])
			},
			// The answer is complete but the archive in it is cut off.
			"archive cut off": serving(body[:len(body)/2]),
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				url := site(t, map[string]bool{dumpID: true}, serve)

				_, err := listenbrainzdump.NewSource(url, nil, newLogger(t)).ReadListeningDump(context.Background(), dumpID)

				assert.ErrorIs(t, err, apperr.ErrUnavailable)
			})
		}
	})

	t.Run("a site that stops sending", func(t *testing.T) {
		t.Parallel()
		body := largeArchive(t)
		for name, sent := range map[string]int{"before the answer": 0, "part way": len(body) / 2} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					server := httptest.NewTestServer(t, siteHandler(map[string]bool{dumpID: true}, func(w http.ResponseWriter, r *http.Request) {
						if sent > 0 {
							_, _ = w.Write(body[:sent])
							_ = http.NewResponseController(w).Flush()
						}
						<-r.Context().Done()
					}))
					source := listenbrainzdump.NewSource(server.URL+"/fullexport/", server.Client(), newLogger(t))
					// Far beyond the limit, as the job's own deadline is.
					ctx, cancel := context.WithTimeout(t.Context(), 4*time.Hour)
					defer cancel()
					start := time.Now()

					_, err := source.ReadListeningDump(ctx, dumpID)

					assert.ErrorIs(t, err, apperr.ErrUnavailable)
					assert.Equal(t, 2*time.Minute, time.Since(start))
				})
			})
		}
	})

	t.Run("a caller that gives up", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		url := site(t, map[string]bool{dumpID: true}, func(_ http.ResponseWriter, r *http.Request) {
			cancel()
			<-r.Context().Done()
		})

		_, err := listenbrainzdump.NewSource(url, nil, newLogger(t)).ReadListeningDump(ctx, dumpID)

		assert.ErrorIs(t, err, context.Canceled)
		assert.ErrorIs(t, err, apperr.ErrCanceled)
	})

	t.Run("the connection is closed once the statistics end", func(t *testing.T) {
		t.Parallel()
		// The archive goes on long after the statistics: a member of 64 MiB
		// that does not compress.
		rest := make([]byte, 64<<20)
		chacha := rand.NewChaCha8([32]byte{1})
		_, _ = chacha.Read(rest)
		body := archive(t,
			member{statisticsName, line(1, entry(artistA, "A", 6)) + "\n"},
			member{"listenbrainz-statistics-dump-" + dumpID + "/lbdump/statistics/artists_week.jsonl", string(rest)},
		)
		served := make(chan error, 1)
		url := site(t, map[string]bool{dumpID: true}, func(w http.ResponseWriter, _ *http.Request) {
			_, err := w.Write(body)
			served <- err
		})

		dump, err := listenbrainzdump.NewSource(url, nil, newLogger(t)).ReadListeningDump(context.Background(), dumpID)

		require.NoError(t, err)
		assert.Len(t, dump.Listeners, 1)
		select {
		case err := <-served:
			var netErr *net.OpError
			assert.ErrorAs(t, err, &netErr, "the server could not send the whole archive")
		case <-time.After(10 * time.Second):
			t.Fatal("the server is still sending: the connection was not closed")
		}
	})

	t.Run("a dump the site does not list", func(t *testing.T) {
		t.Parallel()
		url := site(t, map[string]bool{dumpID: true}, nil)

		_, err := listenbrainzdump.NewSource(url, nil, newLogger(t)).ReadListeningDump(context.Background(), "20260101-000003")

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("not a dump identifier", func(t *testing.T) {
		t.Parallel()
		_, err := listenbrainzdump.NewSource("http://example.invalid/", nil, newLogger(t)).ReadListeningDump(context.Background(), "../LATEST")

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})
}

// compressed is the bytes as a zstd stream.
func compressed(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	require.NoError(t, err)
	_, err = zw.Write(b)
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

// largeArchive is a statistics archive of many lines that differ, so that half
// of its bytes hold only part of the statistics.
func largeArchive(t *testing.T) []byte {
	t.Helper()
	lines := make([]string, 20000)
	for i := range lines {
		lines[i] = line(i, entry(fmt.Sprintf("00000000-0000-4000-8000-%012d", i), fmt.Sprint(i*7919), i%97+1))
	}
	return statisticsArchive(t, lines...)
}

// Package listenbrainzdump reads the ListenBrainz listening dumps, the source of
// the similar artists Liverty Music keeps (OpenSpec change
// keep-similar-artists-in-own-db).
//
// MetaBrainz publishes each full dump in a directory of its own. This package
// reads one archive of it, the statistics archive, and of that archive only the
// head up to the end of the all-time artist statistics, then closes the
// connection. The archive is streamed through zstd into a tar reader, so
// nothing is written to disk. The published checksum covers the whole archive
// and therefore cannot be verified.
package listenbrainzdump

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/api"
	"github.com/liverty-music/backend/pkg/httpx"
)

const (
	// DefaultBaseURL is where MetaBrainz publishes the full ListenBrainz
	// dumps: one directory for each dump.
	DefaultBaseURL = "https://data.metabrainz.org/pub/musicbrainz/listenbrainz/fullexport/"

	userAgent = "LivertyMusic/1.0.0 ( contact: support@liverty-music.app )"

	// metadataTimeout bounds each request for a directory listing. The
	// download itself has no overall deadline: it takes minutes.
	metadataTimeout = 30 * time.Second

	// downloadStallTimeout is how long the download may send nothing before it
	// is given up as a site that stopped answering.
	downloadStallTimeout = 2 * time.Minute

	// maxMetadataBytes caps a directory listing.
	maxMetadataBytes = 1 << 20

	// maxWalkBack is how many dump directories GetPublishedListeningDump looks
	// at for a complete one.
	maxWalkBack = 10
)

// dumpIDPattern matches a dump identifier, "20261215-000003".
var dumpIDPattern = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}$`)

// dirLinkPattern finds a dump directory link in the site's index, such as
// "listenbrainz-dump-2852-20261215-000003-full/": the directory's name, which
// holds a sequence number, and the dump identifier in it.
var dirLinkPattern = regexp.MustCompile(`href="(listenbrainz-dump-[0-9]+-([0-9]{8}-[0-9]{6})-full)/"`)

// statisticsArchive is the name of the archive of a dump this package reads.
func statisticsArchive(dumpID string) string {
	return "listenbrainz-statistics-dump-" + dumpID + ".tar.zst"
}

// dumpDir is a dump's directory on the site.
type dumpDir struct {
	name, dumpID string
}

// Source implements [entity.ListeningDumpSource] over MetaBrainz's download
// site.
type Source struct {
	baseURL string
	client  *http.Client
	logger  *logging.Logger
}

var _ entity.ListeningDumpSource = (*Source)(nil)

// NewSource creates a source reading from baseURL (normally
// [DefaultBaseURL]) with client; a nil client gets a plain one. The client must
// have no overall timeout, since the download takes minutes; the source itself
// gives up a request whose site sends nothing for [downloadStallTimeout].
func NewSource(baseURL string, client *http.Client, logger *logging.Logger) *Source {
	if client == nil {
		client = &http.Client{}
	}
	bounded := *client
	bounded.Transport = httpx.NewStallTransport(client.Transport, downloadStallTimeout)
	return &Source{baseURL: strings.TrimRight(baseURL, "/") + "/", client: &bounded, logger: logger}
}

// GetPublishedListeningDump implements [entity.ListeningDumpSource]. A dump is
// complete when its directory lists the checksum of its statistics archive.
func (s *Source) GetPublishedListeningDump(ctx context.Context) (string, error) {
	dirs, err := s.listDumps(ctx)
	if err != nil {
		return "", err
	}
	for _, d := range dirs[:min(len(dirs), maxWalkBack)] {
		listing, err := s.get(ctx, d.name+"/")
		if err != nil {
			if errors.Is(err, apperr.ErrNotFound) {
				continue
			}
			return "", err
		}
		if strings.Contains(string(listing), `href="`+statisticsArchive(d.dumpID)+`.sha256"`) {
			return d.dumpID, nil
		}
		s.logger.Info(ctx, "the listening dump is not complete yet", slog.String("dump_id", d.dumpID))
	}
	return "", apperr.New(codes.NotFound, "the listening service lists no complete listening dump")
}

// listDumps returns the dump directories the site's index lists, newest first.
func (s *Source) listDumps(ctx context.Context) ([]dumpDir, error) {
	index, err := s.get(ctx, "")
	if err != nil {
		return nil, err
	}
	var dirs []dumpDir
	for _, m := range dirLinkPattern.FindAllStringSubmatch(string(index), -1) {
		dirs = append(dirs, dumpDir{name: m[1], dumpID: m[2]})
	}
	slices.SortFunc(dirs, func(a, b dumpDir) int { return strings.Compare(b.dumpID, a.dumpID) })
	return dirs, nil
}

// get reads a directory listing of the site. A site that does not answer in
// time cannot be reached: only the caller's own deadline is reported as one.
func (s *Source) get(ctx context.Context, path string) ([]byte, error) {
	bounded, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	body, err := s.read(bounded, path)
	if err != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return nil, apperr.New(codes.Unavailable, "the listening service's download site does not answer",
			slog.String("path", path))
	}
	return body, err
}

// read requests a small file of the site and returns its content.
func (s *Source) read(ctx context.Context, path string) ([]byte, error) {
	resp, err := s.open(ctx, path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes))
	if err != nil {
		return nil, api.FromHTTP(err, nil, "failed to read the listening service's download site", slog.String("path", path))
	}
	return body, nil
}

// open requests a file of the site and returns the response when it is 2xx;
// the caller closes the body. A missing file is NotFound, an unreachable site
// or a server error Unavailable.
func (s *Source) open(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.baseURL+path, nil)
	if err != nil {
		return nil, apperr.Wrap(err, codes.Internal, "failed to build a request to the listening service's download site", slog.String("path", path))
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, api.FromHTTP(err, nil, "failed to reach the listening service's download site", slog.String("path", path))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
			// The shared status policy maps a 503 to ResourceExhausted; the
			// spec's word for a site that cannot serve right now is
			// Unavailable.
			return nil, apperr.New(codes.Unavailable, "the listening service's download site cannot serve now",
				slog.String("path", path), slog.Int("status", resp.StatusCode))
		}
		return nil, api.FromHTTP(nil, resp, "the listening service's download site refused a request", slog.String("path", path))
	}
	return resp, nil
}

// readError records the first error the response body returned other than the
// end of the stream, so a failed download is told from a dump in another form.
type readError struct {
	r   io.Reader
	err error
}

func (r *readError) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && r.err == nil {
		r.err = err
	}
	return n, err
}

// downloadFailure is the Unavailable (or context) error for a download that
// stopped.
func downloadFailure(err error, dumpID string) error {
	return api.FromHTTP(err, nil, fmt.Sprintf("the download of listening dump %s stopped", dumpID), slog.String("dump_id", dumpID))
}

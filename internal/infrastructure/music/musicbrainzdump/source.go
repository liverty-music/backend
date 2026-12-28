// Package musicbrainzdump reads the MusicBrainz full data dump, the source of
// Liverty Music's copy of the music catalog (OpenSpec change
// mirror-musicbrainz-catalog).
//
// It reads only mbdump.tar.bz2, the core dump, whose data is CC0 and free for
// commercial use. It never reads the other archives of a dump: mbdump-derived
// (tags, genres, ratings, annotations) is CC BY-NC-SA, and the edit history
// and the Live Data Feed are not licensed for this use.
//
// The dump is streamed once over HTTP through its SHA-256 checksum and a bzip2
// reader into a tar reader, so nothing is written to disk.
package musicbrainzdump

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
	// DefaultBaseURL is where MetaBrainz publishes the full exports: one
	// directory per dump, a LATEST file naming the newest, and a SHA256SUMS
	// file in each directory.
	DefaultBaseURL = "https://data.metabrainz.org/pub/musicbrainz/data/fullexport/"

	userAgent = "LivertyMusic/1.0.0 ( contact: support@liverty-music.app )"

	// coreArchive is the one archive of a dump this package reads.
	coreArchive = "mbdump.tar.bz2"

	// metadataTimeout bounds each request for a small file (LATEST, a
	// directory listing, SHA256SUMS). The download itself has no overall
	// deadline: it takes minutes to an hour.
	metadataTimeout = 30 * time.Second

	// downloadStallTimeout is how long the download may send nothing before it
	// is given up as a site that stopped answering.
	downloadStallTimeout = 2 * time.Minute

	// maxMetadataBytes caps a small file read.
	maxMetadataBytes = 1 << 20

	// maxWalkBack is how many older dump directories GetPublishedDump looks
	// at when the newest is not complete.
	maxWalkBack = 10
)

// dumpIDPattern matches the directory name of a dump, "20261202-002233".
var dumpIDPattern = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}$`)

// dirLinkPattern finds a dump directory link in the download site's index.
var dirLinkPattern = regexp.MustCompile(`href="([0-9]{8}-[0-9]{6})/"`)

// Source implements [entity.CatalogSource] over MetaBrainz's download site.
type Source struct {
	baseURL string
	client  *http.Client
	logger  *logging.Logger
}

var _ entity.CatalogSource = (*Source)(nil)

// NewSource creates a source reading from baseURL (normally
// [DefaultBaseURL]) with client; a nil client gets a plain one. The client must
// have no overall timeout, since the download takes minutes to an hour; the
// source itself gives up a request whose site sends nothing for
// [downloadStallTimeout].
func NewSource(baseURL string, client *http.Client, logger *logging.Logger) *Source {
	if client == nil {
		client = &http.Client{}
	}
	bounded := *client
	bounded.Transport = httpx.NewStallTransport(client.Transport, downloadStallTimeout)
	return &Source{baseURL: strings.TrimRight(baseURL, "/") + "/", client: &bounded, logger: logger}
}

// GetPublishedDump implements [entity.CatalogSource].
func (s *Source) GetPublishedDump(ctx context.Context) (string, error) {
	latestBody, err := s.get(ctx, "LATEST")
	if err != nil {
		return "", err
	}
	latest := strings.TrimSpace(string(latestBody))
	if !dumpIDPattern.MatchString(latest) {
		return "", apperr.New(codes.Unavailable, "the catalog's LATEST file does not name a dump", slog.String("latest", latest))
	}

	complete, err := s.isComplete(ctx, latest)
	if err != nil {
		return "", err
	}
	if complete {
		return latest, nil
	}

	// The newest directory is still being published: pass over it for the
	// newest older one that is complete.
	s.logger.Info(ctx, "the newest dump is not complete yet", slog.String("dump_id", latest))
	index, err := s.get(ctx, "")
	if err != nil {
		return "", err
	}
	var older []string
	for _, m := range dirLinkPattern.FindAllStringSubmatch(string(index), -1) {
		if m[1] < latest {
			older = append(older, m[1])
		}
	}
	slices.Sort(older)
	slices.Reverse(older)
	for _, id := range older[:min(len(older), maxWalkBack)] {
		complete, err := s.isComplete(ctx, id)
		if err != nil {
			return "", err
		}
		if complete {
			return id, nil
		}
	}
	return "", apperr.New(codes.NotFound, "the catalog lists no complete dump")
}

// isComplete reports whether the dump's checksum list is published and names
// the core archive.
func (s *Source) isComplete(ctx context.Context, dumpID string) (bool, error) {
	body, err := s.get(ctx, dumpID+"/SHA256SUMS")
	if err != nil {
		if errors.Is(err, apperr.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	_, ok := checksumOf(body, coreArchive)
	return ok, nil
}

// checksumOf finds the hex SHA-256 of file in the content of a SHA256SUMS
// file, whose lines are "<hash> *<file>".
func checksumOf(sums []byte, file string) (string, bool) {
	for line := range strings.Lines(string(sums)) {
		hash, name, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		if strings.TrimPrefix(strings.TrimSpace(name), "*") == file {
			return strings.ToLower(hash), true
		}
	}
	return "", false
}

// get reads a small file of the download site, mapping its failures to apperr
// codes: a missing file is NotFound; an unreachable site, a server error or a
// site that does not answer within [metadataTimeout] Unavailable. Only the
// caller's own deadline is DeadlineExceeded.
func (s *Source) get(ctx context.Context, path string) ([]byte, error) {
	bounded, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	body, err := s.read(bounded, path)
	if err != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return nil, apperr.New(codes.Unavailable, "the catalog's download site does not answer", slog.String("path", path))
	}
	return body, err
}

// read requests a small file of the download site and returns its content.
func (s *Source) read(ctx context.Context, path string) ([]byte, error) {
	resp, err := s.open(ctx, path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes))
	if err != nil {
		return nil, api.FromHTTP(err, nil, "failed to read the catalog's download site", slog.String("path", path))
	}
	return body, nil
}

// open requests a file of the download site and returns the response when it
// is 2xx; the caller closes the body.
func (s *Source) open(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.baseURL+path, nil)
	if err != nil {
		return nil, apperr.Wrap(err, codes.Internal, "failed to build a request to the catalog's download site", slog.String("path", path))
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, api.FromHTTP(err, nil, "failed to reach the catalog's download site", slog.String("path", path))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
			// The shared status policy maps a 503 to ResourceExhausted; the
			// spec's word for a site that cannot serve right now is
			// Unavailable.
			return nil, apperr.New(codes.Unavailable, "the catalog's download site cannot serve now",
				slog.String("path", path), slog.Int("status", resp.StatusCode))
		}
		return nil, api.FromHTTP(nil, resp, "the catalog's download site refused a request", slog.String("path", path))
	}
	return resp, nil
}

// readError records the first error the response body returned other than the
// end of the stream, so a failed download is told from a damaged archive.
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
	return api.FromHTTP(err, nil, fmt.Sprintf("the download of dump %s stopped", dumpID), slog.String("dump_id", dumpID))
}

// Package sitemap serves the fan web's XML sitemap (/sitemap.xml), the list
// of public pages a search engine may find: Welcome, the legal pages and
// every concert page.
//
// Like internal/adapter/linkpreview, the handler only calls a usecase and maps
// entities to an output format.
package sitemap

import (
	"context"
	"encoding/xml"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-logging/logging"
)

// Pattern is the route of the handler on the fan-api Connect server's mux.
// The fan web's Caddy proxies /sitemap.xml to it.
const Pattern = "GET /sitemap.xml"

// cacheTTL bounds how long a published or removed concert page takes to reach
// a newly served sitemap, and how often the public, unlimited endpoint reads
// the catalog. The spec allows 1 hour.
const cacheTTL = 15 * time.Minute

// staleLimit is how long after a read the concerts it found may still be
// listed while the catalog cannot be read: the spec's 1 hour for a removed
// concert page to leave the sitemap.
const staleLimit = time.Hour

// retryAfter is how long a sitemap served after a failed read is reused, so a
// failing database is not read once per request.
const retryAfter = time.Minute

// readTimeout bounds the read of the catalog, which does not end with the
// request that started it.
const readTimeout = 10 * time.Second

// staticPaths are the fan web's public pages other than the concert pages:
// Welcome and the legal pages.
var staticPaths = []string{
	"/welcome",
	"/legal/terms",
	"/legal/privacy",
	"/legal/commercial-transactions",
	"/legal/licenses",
}

// urlSet is the root element of a sitemap (https://www.sitemaps.org/protocol.html).
type urlSet struct {
	XMLName xml.Name `xml:"http://www.sitemaps.org/schemas/sitemap/0.9 urlset"`
	URLs    []page   `xml:"url"`
}

// page is one <url> of a sitemap.
type page struct {
	Loc string `xml:"loc"`
}

// Handler serves the sitemap. It answers 200 even when the concerts cannot be
// read: it then serves the last sitemap read within staleLimit, so that a
// short outage does not tell search engines every concert page is gone, or
// else the static pages alone.
type Handler struct {
	concerts    usecase.ConcertUseCase
	siteBaseURL string
	logger      *logging.Logger
	now         func() time.Time

	// mu guards the cache and is held while it is filled, so concurrent
	// requests read the catalog once.
	mu      sync.Mutex
	body    []byte
	expires time.Time
	// lastRead is the sitemap of the last successful read, usable until
	// staleUntil.
	lastRead   []byte
	staleUntil time.Time
}

// NewHandler creates the sitemap handler. siteBaseURL is the fan web origin
// (e.g. "https://liverty-music.app").
func NewHandler(concerts usecase.ConcertUseCase, siteBaseURL string, logger *logging.Logger) *Handler {
	return &Handler{
		concerts:    concerts,
		siteBaseURL: strings.TrimRight(siteBaseURL, "/"),
		logger:      logger,
		now:         time.Now,
	}
}

// ServeHTTP writes the sitemap.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := h.sitemap(r.Context())
	if err != nil {
		h.logger.Error(r.Context(), "failed to render the sitemap", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	// The handler's own cache is the only one, so cacheTTL bounds the delay.
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// sitemap returns the cached sitemap, or builds one.
func (h *Handler) sitemap(ctx context.Context) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	now := h.now()
	if h.body != nil && now.Before(h.expires) {
		return h.body, nil
	}

	// What is read is cached for every caller, so a caller that disconnects
	// must not turn it into a failed read.
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), readTimeout)
	defer cancel()
	concerts, readErr := h.concerts.ListPublished(readCtx)
	if readErr != nil {
		h.logger.Warn(ctx, "failed to list the concerts for the sitemap",
			slog.String("error", readErr.Error()))
		if h.lastRead != nil && now.Before(h.staleUntil) {
			h.body, h.expires = h.lastRead, earlier(now.Add(retryAfter), h.staleUntil)
			return h.body, nil
		}
	}

	body, err := h.encode(concerts)
	if err != nil {
		return nil, err
	}
	if readErr != nil {
		h.body, h.expires = body, now.Add(retryAfter)
		return body, nil
	}
	h.body, h.expires = body, now.Add(cacheTTL)
	h.lastRead, h.staleUntil = body, now.Add(staleLimit)
	return body, nil
}

// encode writes the sitemap of the static pages and the concerts' pages.
func (h *Handler) encode(concerts []*entity.Concert) ([]byte, error) {
	pages := make([]page, 0, len(staticPaths)+len(concerts))
	for _, p := range staticPaths {
		pages = append(pages, page{Loc: h.siteBaseURL + p})
	}
	for _, c := range concerts {
		pages = append(pages, page{Loc: h.siteBaseURL + "/concerts/" + c.ID})
	}
	encoded, err := xml.Marshal(urlSet{URLs: pages})
	if err != nil {
		return nil, fmt.Errorf("encode sitemap: %w", err)
	}
	return append([]byte(xml.Header), encoded...), nil
}

// earlier returns the earlier of two times.
func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

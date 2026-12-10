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

// Handler serves the sitemap. It always answers 200: when the concerts cannot
// be read, the sitemap lists the static pages.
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

// sitemap returns the cached sitemap, or builds one. A sitemap built without
// the concerts is not cached, so the next request reads them again.
func (h *Handler) sitemap(ctx context.Context) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	now := h.now()
	if h.body != nil && now.Before(h.expires) {
		return h.body, nil
	}

	pages := make([]page, 0, len(staticPaths))
	for _, p := range staticPaths {
		pages = append(pages, page{Loc: h.siteBaseURL + p})
	}

	concerts, readErr := h.concerts.ListPublished(ctx)
	if readErr != nil {
		h.logger.Warn(ctx, "failed to list the concerts for the sitemap; serving the static pages",
			slog.String("error", readErr.Error()))
	}
	for _, c := range concerts {
		pages = append(pages, page{Loc: h.siteBaseURL + "/concerts/" + c.ID})
	}

	encoded, err := xml.Marshal(urlSet{URLs: pages})
	if err != nil {
		return nil, fmt.Errorf("encode sitemap: %w", err)
	}
	body := append([]byte(xml.Header), encoded...)
	if readErr == nil {
		h.body, h.expires = body, now.Add(cacheTTL)
	}
	return body, nil
}

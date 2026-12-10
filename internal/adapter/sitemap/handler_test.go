package sitemap_test

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/adapter/sitemap"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const (
	siteBaseURL = "https://liverty-music.app"
	eventID     = "019a0000-0000-7000-8000-0000000000e1"
	eventURL    = siteBaseURL + "/concerts/" + eventID
)

// staticURLs are the pages the sitemap lists whatever the catalog holds.
var staticURLs = []string{
	siteBaseURL + "/welcome",
	siteBaseURL + "/legal/terms",
	siteBaseURL + "/legal/privacy",
	siteBaseURL + "/legal/commercial-transactions",
	siteBaseURL + "/legal/licenses",
}

type fixture struct {
	uc     *mocks.MockConcertUseCase
	server *httptest.Server
	// advance moves the handler's clock forward.
	advance func(time.Duration)
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	logger, err := logging.New()
	require.NoError(t, err)
	uc := mocks.NewMockConcertUseCase(t)
	// A trailing slash of the origin must not double the one of the path.
	h := sitemap.NewHandler(uc, siteBaseURL+"/", logger)

	var (
		mu  sync.Mutex
		now = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	)
	h.SetNow(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})

	mux := http.NewServeMux()
	mux.Handle(sitemap.Pattern, h)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &fixture{uc: uc, server: srv, advance: func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(d)
	}}
}

// locations requests /sitemap.xml, checks that it is an XML sitemap and
// returns the addresses it lists.
func (f *fixture) locations(t *testing.T) []string {
	t.Helper()
	resp, err := http.Get(f.server.URL + "/sitemap.xml")
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "application/xml; charset=utf-8", resp.Header.Get("Content-Type"))
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	var doc struct {
		XMLName xml.Name
		URLs    []struct {
			Loc string `xml:"loc"`
		} `xml:"url"`
	}
	require.NoError(t, xml.Unmarshal(body, &doc))
	assert.Equal(t, xml.Name{Space: "http://www.sitemaps.org/schemas/sitemap/0.9", Local: "urlset"}, doc.XMLName)
	locs := make([]string, len(doc.URLs))
	for i, u := range doc.URLs {
		locs[i] = u.Loc
	}
	return locs
}

func publishedConcert() *entity.Concert {
	c := &entity.Concert{}
	c.ID = eventID
	return c
}

func TestHandler_PublishedConcertListed(t *testing.T) {
	// @spec components/infrastructure/fan/web/global/search-indexing "Published concert listed"
	t.Parallel()
	f := newFixture(t)
	f.uc.EXPECT().ListPublished(mock.Anything).Return([]*entity.Concert{}, nil).Once()

	assert.Equal(t, staticURLs, f.locations(t))

	// The Organizer publishes. The cached sitemap is served without reading
	// the catalog again for less than 15 minutes.
	f.advance(15*time.Minute - time.Second)
	assert.NotContains(t, f.locations(t), eventURL)

	// 15 minutes after the read, well within the hour, the page is listed.
	f.advance(time.Second)
	f.uc.EXPECT().ListPublished(mock.Anything).Return([]*entity.Concert{publishedConcert()}, nil).Once()
	assert.Equal(t, append(append([]string{}, staticURLs...), eventURL), f.locations(t))
}

func TestHandler_ConcertsUnreadable(t *testing.T) {
	// @spec components/infrastructure/fan/web/global/search-indexing "Concerts unreadable"
	t.Parallel()
	f := newFixture(t)
	f.uc.EXPECT().ListPublished(mock.Anything).Return(nil, apperr.New(codes.Unavailable, "db down")).Once()

	assert.Equal(t, staticURLs, f.locations(t))

	// For a minute the answer is reused, so a failing database is not read
	// once per request.
	f.advance(time.Minute - time.Second)
	assert.Equal(t, staticURLs, f.locations(t))

	// Then the next request reads the concerts again.
	f.advance(time.Second)
	f.uc.EXPECT().ListPublished(mock.Anything).Return([]*entity.Concert{publishedConcert()}, nil).Once()
	assert.Contains(t, f.locations(t), eventURL)
}

func TestHandler_ConcertsUnreadableAfterASuccessfulRead(t *testing.T) {
	// @spec components/infrastructure/fan/web/global/search-indexing "Concerts unreadable"
	t.Parallel()
	f := newFixture(t)
	f.uc.EXPECT().ListPublished(mock.Anything).Return([]*entity.Concert{publishedConcert()}, nil).Once()
	assert.Contains(t, f.locations(t), eventURL)

	// A crawler that comes during a short outage does not see every concert
	// page disappear.
	f.uc.EXPECT().ListPublished(mock.Anything).Return(nil, apperr.New(codes.Unavailable, "db down"))
	f.advance(15 * time.Minute)
	assert.Contains(t, f.locations(t), eventURL)

	// A concert page that no longer exists must leave within an hour, so the
	// last read is not served beyond that.
	f.advance(45 * time.Minute)
	assert.Equal(t, staticURLs, f.locations(t))
}

// A crawler that gives up while the concerts are read must not decide what the
// next ones are served.
func TestHandler_AbandonedRequestStillReadsTheConcerts(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.uc.EXPECT().ListPublished(mock.Anything).RunAndReturn(
		func(ctx context.Context) ([]*entity.Concert, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return []*entity.Concert{publishedConcert()}, nil
		}).Once()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/sitemap.xml", nil)
	f.server.Config.Handler.ServeHTTP(httptest.NewRecorder(), req)

	assert.Contains(t, f.locations(t), eventURL)
}

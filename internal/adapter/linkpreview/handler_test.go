package linkpreview_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	pbmocks "github.com/liverty-music/backend/internal/adapter/pb/mocks"

	"github.com/liverty-music/backend/internal/adapter/linkpreview"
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
	eventID       = "019a0000-0000-7000-8000-0000000000e1"
	day2ID        = "019a0000-0000-7000-8000-0000000000e2"
	seriesID      = "019a0000-0000-7000-8000-0000000000a1"
	organizerID   = "019a0000-0000-7000-8000-0000000000f1"
	seriesImageID = "019a0000-0000-7000-8000-0000000000c1"
	siteBaseURL   = "https://liverty-music.app"
	cdnBaseURL    = "https://cdn.example.com"
)

// wallTime returns the time of day at hour:minute at the Venue.
func wallTime(hour, minute int) *entity.TimeOfDay {
	return &entity.TimeOfDay{Hour: hour, Minute: minute}
}

// fakeZones answers ListByCountry with the time zones of each country, and
// fails for a country it has none of.
type fakeZones map[string][]*entity.AreaTimeZone

func (z fakeZones) ListByCountry(_ context.Context, country string) (*entity.CountryAreas, error) {
	zones, ok := z[country]
	if !ok {
		return nil, apperr.New(codes.NotFound, "no such country")
	}
	return &entity.CountryAreas{TimeZones: zones}, nil
}

// concertOpts customise the fixture Concert.
type concertOpts struct {
	title string
	state entity.PublishState
	cover bool
	desc  string
}

func newConcert(id string, date time.Time, o concertOpts) *entity.Concert {
	if o.title == "" {
		o.title = "ONE MAN LIVE"
	}
	if o.state == "" {
		o.state = entity.PublishStatePublished
	}
	org := organizerID
	visibility := entity.SeriesVisibilityPublic
	state := o.state
	area := "JP-13"
	s := &entity.Series{
		ID: seriesID, Title: o.title, Type: entity.SeriesTypeSingle,
		OrganizerID: &org, Visibility: &visibility, PublishState: &state,
	}
	if o.desc != "" {
		d := o.desc
		s.Description = &d
	}
	if o.cover {
		s.CoverImage = &entity.SeriesImage{ID: seriesImageID, OrganizerID: organizerID}
	}
	eventState := o.state
	return &entity.Concert{
		ID: id, SeriesID: seriesID, LocalDate: date,
		OpenTime: wallTime(18, 0), StartTime: wallTime(19, 0),
		Venue:        &entity.Venue{Name: "Shibuya WWW", AdminArea: &area, TimeZone: new("Asia/Tokyo")},
		PublishState: &eventState,
		Series:       s,
		Artists:      []*entity.Artist{{Name: "The Band"}},
	}
}

var (
	nov20 = time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	nov21 = time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)
)

type fixture struct {
	uc      *mocks.MockConcertUseCase
	handler *linkpreview.Handler
	server  *httptest.Server
}

// cdnURLs returns SeriesImageURLs that compose "<cdnBaseURL>/<organizer>/<image>/<variant>".
func cdnURLs(t *testing.T) *pbmocks.MockSeriesImageURLs {
	t.Helper()
	urls := pbmocks.NewMockSeriesImageURLs(t)
	urls.EXPECT().VariantURL(mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(organizerID, seriesImageID, variant string) string {
			return cdnBaseURL + "/" + organizerID + "/" + seriesImageID + "/" + variant
		}).Maybe()
	return urls
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	logger, err := logging.New()
	require.NoError(t, err)
	uc := mocks.NewMockConcertUseCase(t)
	h := linkpreview.NewHandler(uc, fakeZones{"GB": {{Name: "Europe/London", NameEN: "London", NameJA: new("ロンドン")}}}, linkpreview.NewTagBuilder(siteBaseURL, cdnURLs(t)), logger)
	mux := http.NewServeMux()
	mux.Handle(linkpreview.Pattern, h)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &fixture{uc: uc, handler: h, server: srv}
}

// get requests path and returns the status and body.
func (f *fixture) get(t *testing.T, path string) (int, string) {
	t.Helper()
	resp, err := http.Get(f.server.URL + path)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(body)
}

func metaContent(t *testing.T, body, key string) string {
	t.Helper()
	for _, attr := range []string{`property="` + key + `"`, `name="` + key + `"`} {
		_, after, ok := strings.Cut(body, attr)
		if !ok {
			continue
		}
		rest := after
		const open = ` content="`
		j := strings.Index(rest, open)
		require.GreaterOrEqual(t, j, 0)
		rest = rest[j+len(open):]
		return rest[:strings.Index(rest, `"`)]
	}
	t.Fatalf("meta %q not found in %q", key, body)
	return ""
}

// structuredData returns the JSON-LD of the tag block, decoded.
func structuredData(t *testing.T, body string) map[string]any {
	t.Helper()
	_, after, ok := strings.Cut(body, `<script type="application/ld+json">`)
	require.True(t, ok, "no JSON-LD in %q", body)
	raw, _, ok := strings.Cut(after, "</script>")
	require.True(t, ok)
	var data map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &data))
	return data
}

// element returns the text of the one <name> element of the tag block.
func element(t *testing.T, body, name string) string {
	t.Helper()
	require.Equal(t, 1, strings.Count(body, "<"+name+">"))
	_, after, _ := strings.Cut(body, "<"+name+">")
	text, _, ok := strings.Cut(after, "</"+name+">")
	require.True(t, ok)
	return text
}

func TestHandler_PublishedEvent(t *testing.T) {
	// @spec components/infrastructure/fan/web/global/link-preview "Published event"
	t.Parallel()
	f := newFixture(t)
	c := newConcert(eventID, nov20, concertOpts{cover: true})
	c.Artists = append(c.Artists, &entity.Artist{Name: "Guest Singer"})
	f.uc.EXPECT().Get(mock.Anything, eventID).Return(c, nil).Once()
	f.uc.EXPECT().ListBySeries(mock.Anything, seriesID).Return([]*entity.Concert{c}, nil).Once()

	_, body := f.get(t, "/link-preview/concerts/"+eventID)

	assert.Equal(t, "ONE MAN LIVE | The Band、Guest Singer", element(t, body, "title"))
	assert.Equal(t, metaContent(t, body, "og:title"), element(t, body, "title"))
	assert.Equal(t, 1, strings.Count(body, `name="description"`))
	assert.Equal(t, metaContent(t, body, "og:description"), metaContent(t, body, "description"))
	// Caddy writes the canonical link, so the block carries none.
	assert.NotContains(t, body, "canonical")
	assert.Equal(t, map[string]any{
		"@context":    "https://schema.org",
		"@type":       "MusicEvent",
		"name":        "ONE MAN LIVE",
		"startDate":   "2026-11-20T19:00:00+09:00",
		"eventStatus": "https://schema.org/EventScheduled",
		"location": map[string]any{
			"@type": "Place",
			"name":  "Shibuya WWW",
			"address": map[string]any{
				"@type": "PostalAddress", "addressRegion": "東京都", "addressCountry": "JP",
			},
		},
		"performer": []any{
			map[string]any{"@type": "MusicGroup", "name": "The Band"},
			map[string]any{"@type": "MusicGroup", "name": "Guest Singer"},
		},
		"image": cdnBaseURL + "/" + organizerID + "/" + seriesImageID + "/large",
		"url":   siteBaseURL + "/concerts/" + eventID,
	}, structuredData(t, body))
}

func TestHandler_StructuredDataOfAnEventAbroad(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	c := newConcert(eventID, time.Date(2027, 7, 20, 0, 0, 0, 0, time.UTC), concertOpts{})
	c.StartTime = wallTime(19, 30)
	c.Venue = &entity.Venue{Name: "The Roundhouse", AdminArea: new("GB-ENG"), TimeZone: new("Europe/London")}
	f.uc.EXPECT().Get(mock.Anything, eventID).Return(c, nil).Once()
	f.uc.EXPECT().ListBySeries(mock.Anything, seriesID).Return([]*entity.Concert{c}, nil).Once()

	_, body := f.get(t, "/link-preview/concerts/"+eventID)

	data := structuredData(t, body)
	// British Summer Time.
	assert.Equal(t, "2027-07-20T19:30:00+01:00", data["startDate"])
	assert.Equal(t, map[string]any{"@type": "PostalAddress", "addressRegion": "ENG", "addressCountry": "GB"},
		data["location"].(map[string]any)["address"])
	// Without a cover the brand default image is a preview only.
	assert.NotContains(t, data, "image")
}

func TestHandler_StructuredDataWithoutStartTime(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	c := newConcert(eventID, nov20, concertOpts{})
	c.OpenTime, c.StartTime = nil, nil
	c.Venue = &entity.Venue{Name: "Hall", AdminArea: new("HK"), TimeZone: new("Asia/Hong_Kong")}
	f.uc.EXPECT().Get(mock.Anything, eventID).Return(c, nil).Once()
	f.uc.EXPECT().ListBySeries(mock.Anything, seriesID).Return([]*entity.Concert{c}, nil).Once()

	_, body := f.get(t, "/link-preview/concerts/"+eventID)

	data := structuredData(t, body)
	assert.Equal(t, "2026-11-20", data["startDate"])
	assert.Equal(t, map[string]any{"@type": "PostalAddress", "addressCountry": "HK"},
		data["location"].(map[string]any)["address"])
}

func TestHandler_SharedOnX(t *testing.T) {
	// @spec components/infrastructure/fan/web/global/link-preview "Shared on X"
	t.Parallel()
	f := newFixture(t)
	day1 := newConcert(eventID, nov20, concertOpts{cover: true, desc: "Two nights."})
	f.uc.EXPECT().Get(mock.Anything, eventID).Return(day1, nil).Once()
	f.uc.EXPECT().ListBySeries(mock.Anything, seriesID).Return([]*entity.Concert{
		day1, newConcert(day2ID, nov21, concertOpts{cover: true}),
	}, nil).Once()

	status, body := f.get(t, "/link-preview/concerts/"+eventID)

	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "ONE MAN LIVE | The Band", metaContent(t, body, "og:title"))
	assert.Equal(t,
		"2026年11月20日(金) 開場18:00 開演19:00 日本時間 Shibuya WWW（東京都） 全2公演 11/20(金)・11/21(土) Two nights.",
		metaContent(t, body, "og:description"))
	assert.Equal(t, cdnBaseURL+"/"+organizerID+"/"+seriesImageID+"/large", metaContent(t, body, "og:image"))
	assert.Equal(t, siteBaseURL+"/concerts/"+eventID, metaContent(t, body, "og:url"))
	assert.Equal(t, "website", metaContent(t, body, "og:type"))
	assert.Equal(t, "Liverty Music", metaContent(t, body, "og:site_name"))
	assert.Equal(t, "ja_JP", metaContent(t, body, "og:locale"))
	assert.Equal(t, "en_US", metaContent(t, body, "og:locale:alternate"))
	assert.Equal(t, "summary_large_image", metaContent(t, body, "twitter:card"))
}

func TestHandler_EventAbroad(t *testing.T) {
	// @spec components/infrastructure/fan/web/global/link-preview "Event abroad"
	t.Parallel()
	f := newFixture(t)
	c := newConcert(eventID, time.Date(2027, 2, 20, 0, 0, 0, 0, time.UTC), concertOpts{})
	c.OpenTime, c.StartTime = wallTime(18, 30), wallTime(19, 30)
	c.Venue = &entity.Venue{Name: "The Roundhouse", AdminArea: new("GB-ENG"), TimeZone: new("Europe/London")}
	f.uc.EXPECT().Get(mock.Anything, eventID).Return(c, nil).Once()
	f.uc.EXPECT().ListBySeries(mock.Anything, seriesID).Return([]*entity.Concert{c}, nil).Once()

	_, body := f.get(t, "/link-preview/concerts/"+eventID)

	desc := metaContent(t, body, "og:description")
	assert.Equal(t, "2027年2月20日(土) 開場18:30 開演19:30 ロンドン時間 The Roundhouse", desc)
	assert.NotContains(t, desc, "日本")
}

func TestHandler_ZoneNameWithoutPublishedName(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	c := newConcert(eventID, nov20, concertOpts{})
	c.Venue = &entity.Venue{Name: "Hall", AdminArea: new("US-NY"), TimeZone: new("America/New_York")}
	f.uc.EXPECT().Get(mock.Anything, eventID).Return(c, nil).Once()
	f.uc.EXPECT().ListBySeries(mock.Anything, seriesID).Return([]*entity.Concert{c}, nil).Once()

	_, body := f.get(t, "/link-preview/concerts/"+eventID)

	// The country's zone names cannot be read, so the city of the IANA name
	// stands in for the published name.
	assert.Equal(t, "2026年11月20日(金) 開場18:00 開演19:00 New York時間 Hall", metaContent(t, body, "og:description"))
}

func TestHandler_SingleEventWithoutCover(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	c := newConcert(eventID, nov20, concertOpts{})
	f.uc.EXPECT().Get(mock.Anything, eventID).Return(c, nil).Once()
	f.uc.EXPECT().ListBySeries(mock.Anything, seriesID).Return([]*entity.Concert{c}, nil).Once()

	_, body := f.get(t, "/link-preview/concerts/"+eventID)

	assert.Equal(t, "2026年11月20日(金) 開場18:00 開演19:00 日本時間 Shibuya WWW（東京都）", metaContent(t, body, "og:description"))
	assert.Equal(t, siteBaseURL+"/og-default.png", metaContent(t, body, "og:image"))
}

func TestHandler_LinkWithReferralCode(t *testing.T) {
	// @spec components/infrastructure/fan/web/global/link-preview "Link with a referral code"
	t.Parallel()
	f := newFixture(t)
	c := newConcert(eventID, nov20, concertOpts{})
	f.uc.EXPECT().Get(mock.Anything, eventID).Return(c, nil).Once()
	f.uc.EXPECT().ListBySeries(mock.Anything, seriesID).Return([]*entity.Concert{c}, nil).Once()

	_, body := f.get(t, "/link-preview/concerts/"+eventID+"?ref=member-a")

	assert.Equal(t, siteBaseURL+"/concerts/"+eventID, metaContent(t, body, "og:url"))
	assert.NotContains(t, body, "member-a")
}

func TestHandler_CancelledEvent(t *testing.T) {
	// @spec components/infrastructure/fan/web/global/link-preview "Cancelled event"
	t.Parallel()
	f := newFixture(t)
	c := newConcert(eventID, nov20, concertOpts{state: entity.PublishStateCancelled})
	f.uc.EXPECT().Get(mock.Anything, eventID).Return(c, nil).Once()
	f.uc.EXPECT().ListBySeries(mock.Anything, seriesID).Return([]*entity.Concert{c}, nil).Once()

	_, body := f.get(t, "/link-preview/concerts/"+eventID)

	assert.Equal(t, "【公演中止】ONE MAN LIVE | The Band", metaContent(t, body, "og:title"))
	assert.Equal(t, "【公演中止】ONE MAN LIVE | The Band", element(t, body, "title"))
	// The structured data states the cancellation by its status and keeps
	// what identifies the event.
	data := structuredData(t, body)
	assert.Equal(t, "https://schema.org/EventCancelled", data["eventStatus"])
	assert.Equal(t, "ONE MAN LIVE", data["name"])
	assert.Equal(t, "2026-11-20T19:00:00+09:00", data["startDate"])
}

func TestHandler_SiteDefaults(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		path string
		err  error
		want string
	}{
		{
			// @spec components/infrastructure/fan/web/global/link-preview "Unlisted event link"
			// @spec components/infrastructure/fan/web/global/search-indexing "Concert that does not exist"
			name: "return 200 with a noindex tag alone when the event has no page",
			path: "/link-preview/concerts/" + eventID,
			err:  apperr.New(codes.NotFound, "concert page not found"),
			want: `<meta name="robots" content="noindex">`,
		},
		{
			// @spec components/infrastructure/fan/web/global/link-preview "Event read fails"
			// @spec components/infrastructure/fan/web/global/search-indexing "Concert that cannot be read"
			name: "return 200 with an empty body when the event cannot be read",
			path: "/link-preview/concerts/" + eventID,
			err:  apperr.New(codes.Unavailable, "db down"),
		},
		{
			name: "return 200 with a noindex tag alone for an id that is not a UUID",
			path: "/link-preview/concerts/not-a-uuid",
			want: `<meta name="robots" content="noindex">`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			if tt.err != nil {
				f.uc.EXPECT().Get(mock.Anything, eventID).Return(nil, tt.err).Once()
			}

			status, body := f.get(t, tt.path)

			assert.Equal(t, http.StatusOK, status)
			assert.Equal(t, tt.want, body)
		})
	}
}

func TestHandler_SeriesCancelledWithinCacheTTL(t *testing.T) {
	// @spec components/infrastructure/fan/web/global/link-preview "Series cancelled"
	t.Parallel()
	f := newFixture(t)

	var (
		mu  sync.Mutex
		now = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	)
	f.handler.SetNow(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})
	advance := func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(d)
	}

	published := newConcert(eventID, nov20, concertOpts{})
	cancelled := newConcert(eventID, nov20, concertOpts{state: entity.PublishStateCancelled})
	f.uc.EXPECT().Get(mock.Anything, eventID).Return(published, nil).Once()
	f.uc.EXPECT().ListBySeries(mock.Anything, seriesID).Return([]*entity.Concert{published}, nil).Once()

	_, body := f.get(t, "/link-preview/concerts/"+eventID)
	assert.Equal(t, "ONE MAN LIVE | The Band", metaContent(t, body, "og:title"))

	// The organizer cancels; within the TTL the cached preview is served
	// without reading the usecase again.
	advance(30 * time.Second)
	_, body = f.get(t, "/link-preview/concerts/"+eventID)
	assert.Equal(t, "ONE MAN LIVE | The Band", metaContent(t, body, "og:title"))

	// 60 seconds after the first read the preview reflects the cancellation.
	advance(30 * time.Second)
	f.uc.EXPECT().Get(mock.Anything, eventID).Return(cancelled, nil).Once()
	f.uc.EXPECT().ListBySeries(mock.Anything, seriesID).Return([]*entity.Concert{cancelled}, nil).Once()
	_, body = f.get(t, "/link-preview/concerts/"+eventID)
	assert.True(t, strings.HasPrefix(metaContent(t, body, "og:title"), "【公演中止】"))
}

func TestHandler_EscapesOrganizerText(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	c := newConcert(eventID, nov20, concertOpts{
		title: `LIVE"></title></script><script>alert(1)</script><!--{{env "HOME"}}-->`,
		desc:  `<img src=x onerror=alert(1)> & more`,
	})
	f.uc.EXPECT().Get(mock.Anything, eventID).Return(c, nil).Once()
	f.uc.EXPECT().ListBySeries(mock.Anything, seriesID).Return([]*entity.Concert{c}, nil).Once()

	_, body := f.get(t, "/link-preview/concerts/"+eventID)

	assert.NotContains(t, body, "<script>")
	assert.NotContains(t, body, "<img")
	assert.Contains(t, body, "&lt;script&gt;")
	assert.Contains(t, body, "&amp; more")
	assert.Equal(t, 13, strings.Count(body, "<meta "), "no extra elements are injected")
	assert.Equal(t, 1, strings.Count(body, "<script"), "only the structured data is a script")
	assert.Equal(t, 1, strings.Count(body, "</script>"), "the title cannot close the script")
	// Caddy evaluates the block it includes as a template, whose actions open
	// with "<!--{{".
	assert.NotContains(t, body, "<!--")
	assert.Equal(t, c.Series.Title, structuredData(t, body)["name"])
}

func TestHandler_DescriptionIsTruncated(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	c := newConcert(eventID, nov20, concertOpts{desc: strings.Repeat("あ", 200)})
	f.uc.EXPECT().Get(mock.Anything, eventID).Return(c, nil).Once()
	f.uc.EXPECT().ListBySeries(mock.Anything, seriesID).Return([]*entity.Concert{c}, nil).Once()

	_, body := f.get(t, "/link-preview/concerts/"+eventID)

	desc := []rune(metaContent(t, body, "og:description"))
	assert.Len(t, desc, 100)
	assert.Equal(t, '…', desc[len(desc)-1])
}

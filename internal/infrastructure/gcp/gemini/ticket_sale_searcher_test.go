package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/analytics/posthog"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/genai"
)

const (
	spTourA = "01a05c6a-9e24-701e-88c6-158d7639b711"
	spTourB = "01a06ba9-f4c6-7e6e-ba1f-28cac928dcde"
)

// spNow is the frozen current time of these tests: 2026-10-05 15:00 JST.
var spNow = time.Date(2026, 10, 5, 15, 0, 0, 0, jst)

// spInput has two series: tour A runs from February to March 2027, tour B is
// a single show on 20 December 2026.
func spInput() *entity.PublishedSaleSearchInput {
	return &entity.PublishedSaleSearchInput{
		ArtistName:      "King Gnu",
		OfficialSiteURL: "https://kinggnu.jp/",
		Series: []*entity.SalesSeriesRef{
			{
				SeriesID: spTourA,
				Title:    "KICKOFF",
				EventDates: []time.Time{
					time.Date(2027, 3, 14, 0, 0, 0, 0, jst),
					time.Date(2027, 2, 17, 0, 0, 0, 0, jst),
				},
			},
			{
				SeriesID:   spTourB,
				Title:      "星降る晩餐会",
				EventDates: []time.Time{time.Date(2026, 12, 20, 0, 0, 0, 0, jst)},
			},
		},
	}
}

// fakeGemini records the request and answers with a canned response, or with
// respond when it is set.
type fakeGemini struct {
	resp    *genai.GenerateContentResponse
	err     error
	respond func(call int) (*genai.GenerateContentResponse, error)
	calls   int
	model   string
	text    string
	cfg     *genai.GenerateContentConfig
	cfgs    []*genai.GenerateContentConfig
}

func (f *fakeGemini) generate(
	_ context.Context, model string, contents []*genai.Content, cfg *genai.GenerateContentConfig,
) (*genai.GenerateContentResponse, error) {
	f.calls++
	f.model = model
	f.cfg = cfg
	f.cfgs = append(f.cfgs, cfg)
	f.text = ""
	for _, c := range contents {
		for _, p := range c.Parts {
			f.text += p.Text
		}
	}
	if f.respond != nil {
		return f.respond(f.calls)
	}
	return f.resp, f.err
}

func newTestTicketSaleSearcher(t *testing.T, f *fakeGemini, logs *bytes.Buffer) *TicketSaleSearcher {
	t.Helper()
	opts := []logging.Option{logging.WithFormat(logging.FormatJSON)}
	if logs != nil {
		opts = append(opts, logging.WithWriter(logs))
	}
	logger, err := logging.New(opts...)
	require.NoError(t, err)
	return &TicketSaleSearcher{
		generate: f.generate,
		now:      func() time.Time { return spNow },
		config:   TicketSaleSearcherConfig{APIKey: "k", Model: "gemini-3.8-flash", Thinking: "low"},
		logger:   logger,
	}
}

// jsonResponse wraps phases as a finished model response.
func jsonResponse(t *testing.T, phases ...map[string]any) *genai.GenerateContentResponse {
	t.Helper()
	if phases == nil {
		phases = []map[string]any{}
	}
	b, err := json.Marshal(map[string]any{"phases": phases})
	require.NoError(t, err)
	return textResponse(string(b), genai.FinishReasonStop)
}

func textResponse(text string, finish genai.FinishReason, extra ...*genai.Part) *genai.GenerateContentResponse {
	parts := append(extra, &genai.Part{Text: text})
	return &genai.GenerateContentResponse{
		Candidates: []*genai.Candidate{{
			Content:      &genai.Content{Parts: parts},
			FinishReason: finish,
		}},
	}
}

// phase is a sale the model reads in Japan time; start and end are local
// date-times (YYYY-MM-DDTHH:MM).
func phase(series, name, method, start, end string) map[string]any {
	return phaseIn("Asia/Tokyo", series, name, method, start, end)
}

// phaseIn is a sale whose page states its times in the zone named zone, which
// is "" when the page implies none.
func phaseIn(zone, series, name, method, start, end string) map[string]any {
	return map[string]any{
		"series_id":        series,
		"name":             name,
		"method":           method,
		"time_zone":        zone,
		"apply_start_time": start,
		"apply_end_time":   end,
	}
}

func TestTicketSaleSearcher_BuildsRequest(t *testing.T) {
	t.Parallel()

	f := &fakeGemini{resp: jsonResponse(t)}
	s := newTestTicketSaleSearcher(t, f, nil)

	_, err := s.SearchPublishedSales(context.Background(), spInput())
	require.NoError(t, err)
	require.Equal(t, 1, f.calls, "one call per search")
	assert.Equal(t, "gemini-3.8-flash", f.model)

	cfg := f.cfg
	require.Len(t, cfg.Tools, 2)
	search := cfg.Tools[0].GoogleSearch
	require.NotNil(t, search)
	require.NotNil(t, search.TimeRangeFilter)
	assert.Equal(t, spNow.UTC(), search.TimeRangeFilter.EndTime)
	assert.Equal(t, spNow.UTC().Add(-30*24*time.Hour), search.TimeRangeFilter.StartTime)
	assert.NotNil(t, cfg.Tools[1].URLContext)

	require.NotNil(t, cfg.ToolConfig)
	require.NotNil(t, cfg.ToolConfig.IncludeServerSideToolInvocations)
	assert.True(t, *cfg.ToolConfig.IncludeServerSideToolInvocations)

	assert.Equal(t, "application/json", cfg.ResponseMIMEType)
	assert.Nil(t, cfg.Temperature, "temperature is not sent")
	require.NotNil(t, cfg.ThinkingConfig)
	assert.Equal(t, genai.ThinkingLevelLow, cfg.ThinkingConfig.ThinkingLevel)
	assert.Equal(t, systemInstructionPublishedSales, cfg.SystemInstruction.Parts[0].Text)
	assert.Contains(t, cfg.SystemInstruction.Parts[0].Text,
		"You are done when every sale that the sources announce for each series and that has not ended at the current time is in the answer.",
		"the completion criterion keeps gemini-4-hydrogen searching after the first sale it finds")

	// @spec components/entity/ticket-sale/search-published-sales "Official ticket trade"
	// The exclusion lives in the instruction: the response schema has no method
	// for a trade, so a fake model cannot show it; the integration evaluation
	// checks the behaviour against real pages.
	assert.Contains(t, cfg.SystemInstruction.Parts[0].Text, "Do not include ticket trades or resales between fans.")

	schema, ok := cfg.ResponseJsonSchema.(map[string]any)
	require.True(t, ok)
	items := schema["properties"].(map[string]any)["phases"].(map[string]any)["items"].(map[string]any)
	assert.ElementsMatch(t,
		[]string{"series_id", "name", "method", "time_zone", "apply_start_time", "apply_end_time", "event_ids"},
		items["required"])
	seriesProp := items["properties"].(map[string]any)["series_id"].(map[string]any)
	assert.Equal(t, []string{spTourA, spTourB}, seriesProp["enum"])

	assert.Equal(t, "Current time: 2026-10-05T15:00:00+09:00\n"+
		"Artist: King Gnu\n"+
		"Official site: https://kinggnu.jp/\n\n"+
		"Series:\n"+
		"- id: "+spTourA+"\n  title: KICKOFF\n  event_period: 2027-02-17 to 2027-03-14\n"+
		"- id: "+spTourB+"\n  title: 星降る晩餐会\n  event_period: 2026-12-20 to 2026-12-20\n",
		f.text)
}

func TestTicketSaleSearcher_Checks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		phases []map[string]any
		want   []*entity.DiscoveredTicketSale
		// input replaces spInput when set.
		input *entity.PublishedSaleSearchInput
	}{
		{
			// @spec components/entity/ticket-sale/search-published-sales "Two rounds announced ahead"
			// The input names both tours; the sales are attributed to tour A only.
			name: "Two rounds announced ahead",
			phases: []map[string]any{
				phase(spTourA, "抽選", "lottery", "2026-10-06T18:00", "2026-10-22T23:59"),
				phase(spTourA, "抽選", "lottery", "2026-11-10T18:00", "2026-11-19T23:59"),
			},
			want: []*entity.DiscoveredTicketSale{
				{SeriesID: spTourA, Name: "抽選", Method: entity.TicketSaleMethodLottery,
					SaleStartTime: time.Date(2026, 10, 6, 18, 0, 0, 0, jst), SaleEndTime: time.Date(2026, 10, 22, 23, 59, 0, 0, jst)},
				{SeriesID: spTourA, Name: "抽選", Method: entity.TicketSaleMethodLottery,
					SaleStartTime: time.Date(2026, 11, 10, 18, 0, 0, 0, jst), SaleEndTime: time.Date(2026, 11, 19, 23, 59, 0, 0, jst)},
			},
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Artist with two tours"
			name: "Artist with two tours",
			phases: []map[string]any{
				phase(spTourA, "FC先行", "lottery", "2026-10-06T18:00", "2026-10-22T23:59"),
			},
			want: []*entity.DiscoveredTicketSale{
				{SeriesID: spTourA, Name: "FC先行", Method: entity.TicketSaleMethodLottery,
					SaleStartTime: time.Date(2026, 10, 6, 18, 0, 0, 0, jst), SaleEndTime: time.Date(2026, 10, 22, 23, 59, 0, 0, jst)},
			},
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Sale already open"
			name: "Sale already open",
			phases: []map[string]any{
				phase(spTourA, "抽選", "lottery", "2026-10-04T18:00", "2026-10-12T23:59"),
			},
			want: []*entity.DiscoveredTicketSale{
				{SeriesID: spTourA, Name: "抽選", Method: entity.TicketSaleMethodLottery,
					SaleStartTime: time.Date(2026, 10, 4, 18, 0, 0, 0, jst), SaleEndTime: time.Date(2026, 10, 12, 23, 59, 0, 0, jst)},
			},
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Sale abroad"
			name: "Sale abroad",
			phases: []map[string]any{
				phaseIn("Asia/Taipei", spTourB, "一般発売", "first_come", "2026-11-01T12:00", "2026-11-03T23:00"),
			},
			want: []*entity.DiscoveredTicketSale{
				{SeriesID: spTourB, Name: "一般発売", Method: entity.TicketSaleMethodFirstCome, TimeZone: "Asia/Taipei",
					SaleStartTime: time.Date(2026, 11, 1, 13, 0, 0, 0, jst), SaleEndTime: time.Date(2026, 11, 4, 0, 0, 0, 0, jst)},
			},
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Year omitted"
			name: "Year omitted",
			phases: []map[string]any{
				phase(spTourA, "抽選", "lottery", "2026-11-10T18:00", "2026-11-19T23:59"),
			},
			want: []*entity.DiscoveredTicketSale{
				{SeriesID: spTourA, Name: "抽選", Method: entity.TicketSaleMethodLottery,
					SaleStartTime: time.Date(2026, 11, 10, 18, 0, 0, 0, jst), SaleEndTime: time.Date(2026, 11, 19, 23, 59, 0, 0, jst)},
			},
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Zone taken from the series"
			name: "Zone taken from the series",
			input: func() *entity.PublishedSaleSearchInput {
				in := spInput()
				in.Series[1].TimeZone = "Europe/London"
				return in
			}(),
			phases: []map[string]any{
				phaseIn("", spTourB, "一般発売", "first_come", "2026-11-01T12:00", "2026-11-03T23:00"),
			},
			want: []*entity.DiscoveredTicketSale{
				{SeriesID: spTourB, Name: "一般発売", Method: entity.TicketSaleMethodFirstCome, TimeZone: "Europe/London",
					SaleStartTime: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC), SaleEndTime: time.Date(2026, 11, 3, 23, 0, 0, 0, time.UTC)},
			},
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "No zone anywhere"
			name: "No zone anywhere",
			phases: []map[string]any{
				phaseIn("", spTourB, "一般発売", "first_come", "2026-11-01T12:00", "2026-11-03T23:00"),
			},
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Zone reported that is not an IANA name"
			name: "Zone reported that is not an IANA name",
			input: func() *entity.PublishedSaleSearchInput {
				in := spInput()
				in.Series[0].TimeZone = "Asia/Tokyo"
				return in
			}(),
			phases: []map[string]any{
				phaseIn("JST", spTourA, "抽選", "lottery", "2026-11-10T18:00", "2026-11-19T23:59"),
			},
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Time skipped by the clock change"
			name: "Time skipped by the clock change",
			input: &entity.PublishedSaleSearchInput{
				ArtistName: "King Gnu",
				Series: []*entity.SalesSeriesRef{{
					SeriesID: spTourA, Title: "US", EventDates: []time.Time{time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC)},
				}},
			},
			phases: []map[string]any{
				phaseIn("America/New_York", spTourA, "一般発売", "first_come", "2027-03-14T02:30", "2027-03-15T12:00"),
			},
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Seconds are cut"
			name: "Seconds are cut",
			phases: []map[string]any{
				phase(spTourA, "抽選", "lottery", "2026-11-10T18:00", "2026-11-19T20:00:30"),
			},
			want: []*entity.DiscoveredTicketSale{
				{SeriesID: spTourA, Name: "抽選", Method: entity.TicketSaleMethodLottery,
					SaleStartTime: time.Date(2026, 11, 10, 18, 0, 0, 0, jst), SaleEndTime: time.Date(2026, 11, 19, 20, 0, 0, 0, jst)},
			},
		},
		{
			name: "year mistaken into the past is dropped",
			phases: []map[string]any{
				phase(spTourA, "抽選", "lottery", "2025-11-10T18:00", "2025-11-19T23:59"),
			},
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Lottery with its application period"
			name: "Lottery with its application period",
			phases: []map[string]any{
				phase(spTourA, "オフィシャル先行", "lottery", "2026-10-06T18:00", "2026-10-22T23:59"),
			},
			want: []*entity.DiscoveredTicketSale{
				{SeriesID: spTourA, Name: "オフィシャル先行", Method: entity.TicketSaleMethodLottery,
					SaleStartTime: time.Date(2026, 10, 6, 18, 0, 0, 0, jst), SaleEndTime: time.Date(2026, 10, 22, 23, 59, 0, 0, jst)},
			},
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "First-come sale until sold out"
			name: "First-come sale until sold out",
			phases: []map[string]any{
				phase(spTourA, "FC先着先行", "first_come", "2026-10-06T18:30", ""),
			},
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Sale without a name"
			name: "Sale without a name",
			phases: []map[string]any{
				phase(spTourA, "", "lottery", "2026-10-06T18:00", "2026-10-22T23:59"),
			},
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Lottery without a stated close"
			name: "Lottery without a stated close",
			phases: []map[string]any{
				phase(spTourA, "抽選", "lottery", "2026-10-06T18:00", ""),
			},
		},
		{
			name: "method not stated is dropped",
			phases: []map[string]any{
				phase(spTourA, "一般発売", "", "2026-10-06T18:00", "2026-10-22T23:59"),
			},
		},
		{
			name: "nothing found",
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Close before open"
			name: "Close before open",
			phases: []map[string]any{
				phase(spTourA, "抽選", "lottery", "2026-11-10T10:00", "2026-11-05T10:00"),
			},
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Opening after the last show"
			name: "Opening after the last show",
			phases: []map[string]any{
				phase(spTourB, "一般発売", "first_come", "2027-01-10T10:00", "2027-01-12T23:59"),
			},
		},
		{
			name: "opening on the last show day is kept",
			phases: []map[string]any{
				phase(spTourB, "一般発売", "first_come", "2026-12-20T10:00", "2026-12-20T12:00"),
			},
			want: []*entity.DiscoveredTicketSale{
				{SeriesID: spTourB, Name: "一般発売", Method: entity.TicketSaleMethodFirstCome,
					SaleStartTime: time.Date(2026, 12, 20, 10, 0, 0, 0, jst), SaleEndTime: time.Date(2026, 12, 20, 12, 0, 0, 0, jst)},
			},
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Unattributable sale"
			name: "Unattributable sale",
			phases: []map[string]any{
				phase("01a06ba9-ef6a-7d7d-81de-d1b11b945026", "抽選", "lottery", "2026-10-06T18:00", "2026-10-22T23:59"),
			},
		},
		{
			name: "unparseable start is dropped",
			phases: []map[string]any{
				phase(spTourA, "一般発売", "first_come", "11月10日 18:00", "2026-11-12T23:59"),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := &fakeGemini{resp: jsonResponse(t, tt.phases...)}
			s := newTestTicketSaleSearcher(t, f, nil)

			in := tt.input
			if in == nil {
				in = spInput()
			}
			got, err := s.SearchPublishedSales(context.Background(), in)
			require.NoError(t, err)
			require.Len(t, got, len(tt.want))
			for i, w := range tt.want {
				assert.Equal(t, w.SeriesID, got[i].SeriesID)
				if w.TimeZone != "" {
					assert.Equal(t, w.TimeZone, got[i].TimeZone)
				}
				assert.Equal(t, w.Name, got[i].Name)
				assert.Equal(t, w.Method, got[i].Method)
				assert.True(t, w.SaleStartTime.Equal(got[i].SaleStartTime), "apply start: got %s", got[i].SaleStartTime)
				assert.True(t, w.SaleEndTime.Equal(got[i].SaleEndTime), "apply end: got %s", got[i].SaleEndTime)
			}
		})
	}
}

// @spec components/entity/ticket-sale/search-published-sales "No series given"
func TestTicketSaleSearcher_NoSeriesGiven(t *testing.T) {
	t.Parallel()

	f := &fakeGemini{resp: jsonResponse(t)}
	s := newTestTicketSaleSearcher(t, f, nil)

	got, err := s.SearchPublishedSales(context.Background(), &entity.PublishedSaleSearchInput{ArtistName: "King Gnu"})
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.Zero(t, f.calls, "no search without a series")
}

func TestTicketSaleSearcher_Failures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		resp      *genai.GenerateContentResponse
		err       error
		wantCode  codes.Code
		wantCalls int
	}{
		{
			// @spec components/entity/ticket-sale/search-published-sales "Spend cap reached"
			// The answer of the Cloud Billing spend cap, observed on 2026-11-30.
			name:     "Spend cap reached",
			err:      genai.APIError{Code: http.StatusForbidden, Status: "PERMISSION_DENIED", Message: "Permission denied on the service."},
			wantCode: codes.PermissionDenied,
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Refused for a limit"
			name:     "Refused for a limit",
			err:      genai.APIError{Code: http.StatusTooManyRequests, Status: "RESOURCE_EXHAUSTED", Message: "rate limit exceeded"},
			wantCode: codes.ResourceExhausted,
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "No result"
			name:     "No result",
			resp:     &genai.GenerateContentResponse{},
			wantCode: codes.Internal,
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Service unreachable"
			name:     "Service unreachable",
			err:      errors.New("dial tcp: connection refused"),
			wantCode: codes.Unavailable,
		},
		{
			name:     "server error",
			err:      genai.APIError{Code: http.StatusServiceUnavailable, Message: "overloaded"},
			wantCode: codes.Unavailable,
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Invalid request rejected twice"
			name:      "Invalid request rejected twice",
			err:       genai.APIError{Code: http.StatusBadRequest, Message: "bad request"},
			wantCode:  codes.InvalidArgument,
			wantCalls: 2,
		},
		{
			name:     "deadline",
			err:      context.DeadlineExceeded,
			wantCode: codes.DeadlineExceeded,
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Result stopped at the output limit"
			name:     "Result stopped at the output limit",
			resp:     textResponse(`{"phases":[{"series_id":`, genai.FinishReasonMaxTokens),
			wantCode: codes.Internal,
		},
		{
			name:     "stopped without content",
			resp:     &genai.GenerateContentResponse{Candidates: []*genai.Candidate{{FinishReason: genai.FinishReasonSafety}}},
			wantCode: codes.Internal,
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Two unreadable results"
			name:      "Two unreadable results",
			resp:      textResponse(`not json`, genai.FinishReasonStop),
			wantCode:  codes.Internal,
			wantCalls: 2,
		},
		{
			name:      "no text twice",
			resp:      textResponse("", genai.FinishReasonStop),
			wantCode:  codes.Internal,
			wantCalls: 2,
		},
		{
			name:      "no content twice",
			resp:      &genai.GenerateContentResponse{Candidates: []*genai.Candidate{{FinishReason: genai.FinishReasonStop}}},
			wantCode:  codes.Internal,
			wantCalls: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := &fakeGemini{resp: tt.resp, err: tt.err}
			s := newTestTicketSaleSearcher(t, f, nil)

			got, err := s.SearchPublishedSales(context.Background(), spInput())
			require.Error(t, err)
			assert.Nil(t, got)
			wantCalls := tt.wantCalls
			if wantCalls == 0 {
				wantCalls = 1
			}
			assert.Equal(t, wantCalls, f.calls)
			var ae *apperr.AppErr
			require.ErrorAs(t, err, &ae)
			assert.Equal(t, tt.wantCode, ae.Code, "got error: %v", err)
		})
	}
}

func TestTicketSaleSearcher_LogsSearchQueries(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	resp := textResponse(`{"phases":[]}`, genai.FinishReasonStop,
		&genai.Part{ToolCall: &genai.ToolCall{
			ToolType: genai.ToolTypeGoogleSearchWeb,
			Args:     map[string]any{"queries": []any{"King Gnu KICKOFF 先行", "King Gnu チケット"}},
		}},
		&genai.Part{ToolCall: &genai.ToolCall{
			ToolType: genai.ToolTypeGoogleSearchWeb,
			Args:     map[string]any{"queries": []any{"clubgnu 2次受付"}},
		}},
	)
	f := &fakeGemini{resp: resp}
	s := newTestTicketSaleSearcher(t, f, &logs)

	_, err := s.SearchPublishedSales(context.Background(), spInput())
	require.NoError(t, err)

	var line map[string]any
	for l := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		if strings.Contains(l, "gemini response metadata") {
			require.NoError(t, json.Unmarshal([]byte(l), &line))
		}
	}
	require.NotNil(t, line, "metadata line is logged")
	assert.Equal(t, []any{"King Gnu KICKOFF 先行", "King Gnu チケット", "clubgnu 2次受付"}, line["search_queries"])
	assert.EqualValues(t, 3, line["search_query_count"])
}

func TestTicketSaleSearcher_ParseCandidateTimes(t *testing.T) {
	t.Parallel()

	start, end := "2026-10-06T18:30", "2026-10-08T23:59:30"
	f := &fakeGemini{resp: jsonResponse(t, phase(spTourA, "一般発売", "first_come", start, end))}
	s := newTestTicketSaleSearcher(t, f, nil)

	got, err := s.SearchPublishedSales(context.Background(), spInput())
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "Asia/Tokyo", got[0].TimeZone)
	assert.True(t, time.Date(2026, 10, 6, 18, 30, 0, 0, jst).Equal(got[0].SaleStartTime))
	assert.True(t, time.Date(2026, 10, 8, 23, 59, 0, 0, jst).Equal(got[0].SaleEndTime), "the seconds are cut")
}

// @spec components/entity/ticket-sale/search-published-sales "Invalid request recovered without the tool report"
func TestTicketSaleSearcher_InvalidRequestRetriedWithoutToolReport(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	f := &fakeGemini{respond: func(call int) (*genai.GenerateContentResponse, error) {
		if call == 1 {
			return nil, genai.APIError{Code: http.StatusBadRequest, Status: "INVALID_ARGUMENT", Message: "bad request"}
		}
		return jsonResponse(t, phase(spTourB, "抽選", "lottery", "2026-10-10T12:00", "2026-10-15T23:59")), nil
	}}
	s := newTestTicketSaleSearcher(t, f, &logs)

	got, err := s.SearchPublishedSales(context.Background(), spInput())

	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, spTourB, got[0].SeriesID)
	require.Len(t, f.cfgs, 2)
	assert.NotNil(t, f.cfgs[0].ToolConfig, "the first request carries the tool-invocation report")
	assert.Nil(t, f.cfgs[1].ToolConfig, "the second request drops it")
	assert.Equal(t, f.cfgs[0].Tools, f.cfgs[1].Tools, "the rest of the request is unchanged")
	assert.Contains(t, logs.String(), `"tool_report_dropped":true`)
}

// TestTicketSaleSearcher_LogsURLContextCounts feeds the URL context tool parts
// recorded from gemini-3.8-flash (2026-10-07): one call for two URLs, one
// retrieved and one not.
func TestTicketSaleSearcher_LogsURLContextCounts(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	resp := textResponse(`{"phases":[]}`, genai.FinishReasonStop,
		&genai.Part{ToolCall: &genai.ToolCall{
			ID:       "call_655975",
			ToolType: genai.ToolTypeURLContext,
			Args:     map[string]any{"urls": []any{"https://kinggnu.jp/live/", "https://kinggnu.jp/missing/"}},
		}},
		&genai.Part{ToolResponse: &genai.ToolResponse{
			ID:       "call_655975",
			ToolType: genai.ToolTypeURLContext,
			Response: map[string]any{"url_metadata": []any{
				map[string]any{"retrieved_url": "https://kinggnu.jp/live/", "url_retrieval_status": "URL_RETRIEVAL_STATUS_SUCCESS"},
				map[string]any{"retrieved_url": "https://kinggnu.jp/missing/", "url_retrieval_status": "URL_RETRIEVAL_STATUS_ERROR"},
			}},
		}},
	)
	s := newTestTicketSaleSearcher(t, &fakeGemini{resp: resp}, &logs)

	_, err := s.SearchPublishedSales(context.Background(), spInput())
	require.NoError(t, err)

	var line map[string]any
	for l := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		if strings.Contains(l, "gemini response metadata") {
			require.NoError(t, json.Unmarshal([]byte(l), &line))
		}
	}
	require.NotNil(t, line, "metadata line is logged")
	assert.EqualValues(t, 1, line["url_context_calls"])
	assert.EqualValues(t, 1, line["url_context_succeeded"])
}

// generationRecorder is a GenerationReporter that records each report.
type generationRecorder struct{ gens []posthog.LLMGeneration }

func (r *generationRecorder) ReportGeneration(_ context.Context, g posthog.LLMGeneration) {
	r.gens = append(r.gens, g)
}

// @spec components/entity/ticket-sale/search-published-sales "Discarded sale"
func TestTicketSaleSearcher_ReportsDiscardedSale(t *testing.T) {
	t.Parallel()

	resp := jsonResponse(t,
		phase(spTourA, "抽選", salesMethodLottery, "2026-11-01T12:00", "2026-11-10T23:59"),
		phase(spTourB, "一般発売", salesMethodFirstCome, "2026-11-20T10:00", "2026-11-22T23:59"),
		// Closed before spNow: discarded.
		phase(spTourB, "一般発売", salesMethodFirstCome, "2026-10-01T10:00", "2026-10-02T23:59"),
	)
	resp.UsageMetadata = &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 50, ToolUsePromptTokenCount: 300}
	f := &fakeGemini{resp: resp}
	s := newTestTicketSaleSearcher(t, f, nil)
	rec := &generationRecorder{}
	s.config.Reporter = rec
	in := spInput()
	in.ArtistID = "artist-1"

	got, err := s.SearchPublishedSales(context.Background(), in)
	require.NoError(t, err)
	require.Len(t, got, 2)

	require.Len(t, rec.gens, 1)
	g := rec.gens[0]
	assert.Equal(t, &posthog.SaleParseResult{
		Returned: 3, Kept: 2, UnreadEvents: 2, Dropped: map[string]int{"already ended": 1}, DroppedResultDates: map[string]int{},
	}, g.Sales)
	assert.Equal(t, posthog.LLMRequest{ArtistID: "artist-1", OfficialSiteURL: "https://kinggnu.jp/", SeriesIDs: []string{spTourA, spTourB}}, g.Request)
	assert.Equal(t, posthog.LLMUsage{PromptTokens: 50, ToolUseTokens: 300}, g.Usage)
	assert.Empty(t, g.ErrorKind)
}

// @spec components/entity/ticket-sale/search-published-sales "Usage report fails"
func TestTicketSaleSearcher_UsageReportFails(t *testing.T) {
	t.Parallel()

	f := &fakeGemini{resp: jsonResponse(t,
		phase(spTourA, "抽選", salesMethodLottery, "2026-11-01T12:00", "2026-11-10T23:59"),
		phase(spTourB, "一般発売", salesMethodFirstCome, "2026-11-20T10:00", "2026-11-22T23:59"),
	)}
	s := newTestTicketSaleSearcher(t, f, nil)
	client := ucmocks.NewMockAnalyticsClient(t)
	client.EXPECT().Capture(mock.Anything, mock.Anything).Return(apperr.New(codes.Unavailable, "posthog down")).Once()
	logger, err := logging.New()
	require.NoError(t, err)
	s.config.Reporter = posthog.NewGenerationReporter(client, logger)

	got, err := s.SearchPublishedSales(context.Background(), spInput())

	require.NoError(t, err)
	assert.Len(t, got, 2)
}

// Every request is reported once with its own error kind, and the sales go to
// the one whose result was read.
func TestTicketSaleSearcher_RepeatsAnUnreadableResult(t *testing.T) {
	t.Parallel()

	invalid := func() (*genai.GenerateContentResponse, error) {
		return nil, genai.APIError{Code: http.StatusBadRequest, Message: "invalid"}
	}
	broken := func() (*genai.GenerateContentResponse, error) {
		return textResponse(`{"phases":[{"series_id":"`, genai.FinishReasonStop), nil
	}
	oneSale := func() (*genai.GenerateContentResponse, error) {
		return jsonResponse(t, phase(spTourB, "抽選", "lottery", "2026-10-10T12:00", "2026-10-15T23:59")), nil
	}
	tests := []struct {
		name    string
		answers []func() (*genai.GenerateContentResponse, error)
		// toolReports says for each request whether it asked for the tool report.
		toolReports []bool
		errorKinds  []string
		wantErr     bool
	}{
		{
			// @spec components/entity/ticket-sale/search-published-sales "Unreadable result, then a readable one"
			name:        "Unreadable result, then a readable one",
			answers:     []func() (*genai.GenerateContentResponse, error){broken, oneSale},
			toolReports: []bool{true, true},
			errorKinds:  []string{"invalid_json", ""},
		},
		{
			name:        "unreadable after the tool report was dropped",
			answers:     []func() (*genai.GenerateContentResponse, error){invalid, broken, oneSale},
			toolReports: []bool{true, false, false},
			errorKinds:  []string{"invalid_request", "invalid_json", ""},
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Repeated request rejected as invalid"
			name:        "Repeated request rejected as invalid",
			answers:     []func() (*genai.GenerateContentResponse, error){broken, invalid, oneSale},
			toolReports: []bool{true, true, false},
			errorKinds:  []string{"invalid_json", "invalid_request", ""},
		},
		{
			name:        "never more than three requests",
			answers:     []func() (*genai.GenerateContentResponse, error){invalid, broken, broken, oneSale},
			toolReports: []bool{true, false, false},
			errorKinds:  []string{"invalid_request", "invalid_json", "invalid_json"},
			wantErr:     true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeGemini{respond: func(call int) (*genai.GenerateContentResponse, error) { return tt.answers[call-1]() }}
			s := newTestTicketSaleSearcher(t, f, nil)
			rec := &generationRecorder{}
			s.config.Reporter = rec

			got, err := s.SearchPublishedSales(context.Background(), spInput())

			if tt.wantErr {
				assert.ErrorIs(t, err, apperr.ErrInternal)
				assert.Nil(t, got)
			} else {
				require.NoError(t, err)
				require.Len(t, got, 1)
				assert.Equal(t, spTourB, got[0].SeriesID)
			}
			var toolReports []bool
			for _, cfg := range f.cfgs {
				toolReports = append(toolReports, cfg.ToolConfig != nil)
			}
			assert.Equal(t, tt.toolReports, toolReports)
			var errorKinds []string
			for i, g := range rec.gens {
				errorKinds = append(errorKinds, g.ErrorKind)
				assert.Equal(t, g.ErrorKind == "", g.Sales != nil, "request %d", i+1)
			}
			assert.Equal(t, tt.errorKinds, errorKinds)
		})
	}
}

// A caller that has given up gets no second request and its own error, not
// the lasting one of a broken result.
//
// @spec components/entity/ticket-sale/search-published-sales "Unreadable result after the caller stopped"
func TestTicketSaleSearcher_NoRepeatAfterTheCallerStopped(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	f := &fakeGemini{respond: func(int) (*genai.GenerateContentResponse, error) {
		cancel()
		return textResponse("not json", genai.FinishReasonStop), nil
	}}
	s := newTestTicketSaleSearcher(t, f, nil)

	_, err := s.SearchPublishedSales(ctx, spInput())

	assert.ErrorIs(t, err, apperr.ErrCanceled)
	assert.Equal(t, 1, f.calls)
}

// @spec components/entity/ticket-sale/search-published-sales "Broken in the middle"
func TestTicketSaleSearcher_LogsWhereAResultBreaks(t *testing.T) {
	t.Parallel()

	text := brokenText(t, 3000, 2000)
	var logs bytes.Buffer
	s := newTestTicketSaleSearcher(t, &fakeGemini{resp: textResponse(text, genai.FinishReasonStop)}, &logs)

	_, err := s.SearchPublishedSales(context.Background(), spInput())
	require.Error(t, err)

	lines := unreadableLogs(t, logs.Bytes())
	require.Len(t, lines, 2, "one for each request")
	for _, line := range lines {
		assert.Equal(t, "WARN", line["level"])
		assert.EqualValues(t, 3000, line["text_length"])
		assert.EqualValues(t, 2000, line["break_position"])
		assert.Equal(t, string([]rune(text)[1499:2500]), line["text_around_break"])
	}
}

// withResultDate returns the phase with the given result_date.
func withResultDate(p map[string]any, date string) map[string]any {
	p["result_date"] = date
	return p
}

func TestTicketSaleSearcher_ResultDate(t *testing.T) {
	t.Parallel()

	nov3 := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	lottery := func() map[string]any {
		return phase(spTourA, "オフィシャル先行", salesMethodLottery, "2026-10-10T18:00", "2026-10-22T23:59")
	}
	tests := []struct {
		name          string
		phase         map[string]any
		want          *time.Time
		droppedReason string
	}{
		{
			// @spec components/entity/ticket-sale/search-published-sales "Lottery page states the result day"
			name:  "lottery page states the result day",
			phase: withResultDate(lottery(), "2026-11-03"),
			want:  &nov3,
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Result day abroad"
			// The stated day is kept as it is, not converted to Japan time.
			name: "result day abroad",
			phase: withResultDate(
				phaseIn("Europe/London", spTourA, "Presale", salesMethodLottery, "2026-10-10T18:00", "2026-10-22T23:59"),
				"2026-11-03"),
			want: &nov3,
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Result announced over several days"
			// The schema asks for the first day of a stated range; the
			// searcher keeps the first day the model returns.
			name:  "result announced over several days",
			phase: withResultDate(lottery(), "2026-11-03"),
			want:  &nov3,
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "No result day on the page"
			name:  "no result day on the page",
			phase: lottery(),
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Result day before the close"
			name:          "result day before the close",
			phase:         withResultDate(lottery(), "2026-10-20"),
			droppedReason: "result_date before the end date",
		},
		{
			name:          "unparsable result day",
			phase:         withResultDate(lottery(), "11月3日"),
			droppedReason: "unparseable result_date",
		},
		{
			name: "first-come sale with a result day",
			phase: withResultDate(
				phase(spTourB, "一般発売", salesMethodFirstCome, "2026-11-20T10:00", "2026-11-22T23:59"),
				"2026-11-25"),
			droppedReason: "result_date on a first-come sale",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newTestTicketSaleSearcher(t, &fakeGemini{resp: jsonResponse(t, tt.phase)}, nil)
			rec := &generationRecorder{}
			s.config.Reporter = rec

			got, err := s.SearchPublishedSales(context.Background(), spInput())
			require.NoError(t, err)

			require.Len(t, got, 1, "the sale itself is always returned")
			assert.Equal(t, tt.want, got[0].ResultDate)
			require.Len(t, rec.gens, 1)
			dropped := map[string]int{}
			if tt.droppedReason != "" {
				dropped[tt.droppedReason] = 1
			}
			assert.Equal(t, dropped, rec.gens[0].Sales.DroppedResultDates)
			wantKept := 0
			if tt.want != nil {
				wantKept = 1
			}
			assert.Equal(t, wantKept, rec.gens[0].Sales.ResultDates)
		})
	}
}

func TestTicketSaleSearcher_ResultDateInSchema(t *testing.T) {
	t.Parallel()

	schema := publishedSalesResponseSchema([]string{spTourA}, []string{"e1"})
	items := schema["properties"].(map[string]any)["phases"].(map[string]any)["items"].(map[string]any)

	assert.Contains(t, items["properties"], "result_date")
	assert.NotContains(t, items["required"], "result_date", "result_date is optional")
}

const (
	spEventMiyagi   = "01a05c6a-0000-7000-8000-000000000001"
	spEventKanagawa = "01a05c6a-0000-7000-8000-000000000002"
	spEventFukuoka  = "01a05c6a-0000-7000-8000-000000000003"
	spEventOtherB   = "01a06ba9-0000-7000-8000-000000000001"
)

// spEventsInput is spInput with the upcoming events of both series: tour A has
// a show each in Miyagi, Kanagawa and Fukuoka, tour B one in Tokyo.
func spEventsInput() *entity.PublishedSaleSearchInput {
	in := spInput()
	day := func(m time.Month, d int) time.Time { return time.Date(2027, m, d, 0, 0, 0, 0, jst) }
	in.Series[0].Events = []*entity.SalesEventRef{
		{ID: spEventMiyagi, Date: day(2, 17), VenueName: "仙台サンプラザ", AdminArea: "JP-04"},
		{ID: spEventKanagawa, Date: day(2, 20), VenueName: "横浜アリーナ", AdminArea: "JP-14"},
		{ID: spEventFukuoka, Date: day(3, 14), VenueName: "マリンメッセ福岡", AdminArea: "JP-40"},
	}
	in.Series[1].Events = []*entity.SalesEventRef{
		{ID: spEventOtherB, Date: time.Date(2026, 12, 20, 0, 0, 0, 0, jst), VenueName: "東京ドーム", AdminArea: "JP-13"},
	}
	return in
}

// withEvents adds event_ids to a phase.
func withEvents(p map[string]any, ids ...string) map[string]any {
	p["event_ids"] = ids
	return p
}

func TestTicketSaleSearcher_RequestCarriesTheEvents(t *testing.T) {
	t.Parallel()

	f := &fakeGemini{resp: jsonResponse(t)}
	s := newTestTicketSaleSearcher(t, f, nil)
	_, err := s.SearchPublishedSales(context.Background(), spEventsInput())
	require.NoError(t, err)

	assert.Contains(t, f.text, "  events:\n"+
		"  - id: "+spEventMiyagi+", date: 2027-02-17, venue: 仙台サンプラザ, area: JP-04\n"+
		"  - id: "+spEventKanagawa+", date: 2027-02-20, venue: 横浜アリーナ, area: JP-14\n")
	schema := f.cfg.ResponseJsonSchema.(map[string]any)
	items := schema["properties"].(map[string]any)["phases"].(map[string]any)["items"].(map[string]any)
	eventIDs := items["properties"].(map[string]any)["event_ids"].(map[string]any)
	assert.Equal(t,
		[]string{spEventMiyagi, spEventKanagawa, spEventFukuoka, spEventOtherB},
		eventIDs["items"].(map[string]any)["enum"],
		"only a given event id can be answered")
}

func TestTicketSaleSearcher_Events(t *testing.T) {
	t.Parallel()

	sale := func() map[string]any {
		return phase(spTourA, "FC先行", "lottery", "2026-10-06T18:00", "2026-10-22T23:59")
	}
	tests := []struct {
		name   string
		answer map[string]any
		want   []string
		// wide is whether the sale is series-wide: it names none of the given
		// events, or every one of them.
		wide bool
	}{
		{
			// @spec components/entity/ticket-sale/search-published-sales "Presale for two cities"
			name:   "Presale for two cities",
			answer: withEvents(sale(), spEventMiyagi, spEventKanagawa),
			want:   []string{spEventMiyagi, spEventKanagawa},
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Pages do not say"
			name:   "Pages do not say",
			answer: withEvents(sale()),
			wide:   true,
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Pages say every show"
			name:   "Pages say every show",
			answer: withEvents(sale(), spEventFukuoka, spEventMiyagi, spEventKanagawa),
			wide:   true,
		},
		{
			// @spec components/entity/ticket-sale/search-published-sales "Event not given"
			name:   "Event not given",
			answer: withEvents(sale(), spEventOtherB),
			wide:   true,
		},
		{
			name:   "an event of another series is ignored beside a given one",
			answer: withEvents(sale(), spEventOtherB, spEventKanagawa),
			want:   []string{spEventKanagawa},
		},
		{
			name:   "an event named twice counts once",
			answer: withEvents(sale(), spEventMiyagi, spEventMiyagi),
			want:   []string{spEventMiyagi},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := &fakeGemini{resp: jsonResponse(t, tt.answer)}
			s := newTestTicketSaleSearcher(t, f, nil)
			got, err := s.SearchPublishedSales(context.Background(), spEventsInput())
			require.NoError(t, err)
			require.Len(t, got, 1, "a sale is never dropped for its events")
			assert.Equal(t, tt.want, got[0].EventIDs)
			assert.Equal(t, tt.wide, got[0].SeriesWide, "series-wide exactly when it names no event")
			assert.NoError(t, got[0].Validate(time.Now()), "a sale never both names events and is series-wide")
		})
	}
}

// @spec components/entity/ticket-sale/search-published-sales "Two shows on one day"
func TestTicketSaleSearcher_TwoShowsOnOneDay(t *testing.T) {
	t.Parallel()

	in := spEventsInput()
	in.Series[0].Events = append(in.Series[0].Events, &entity.SalesEventRef{
		ID: "01a05c6a-0000-7000-8000-000000000004", Date: time.Date(2027, 2, 17, 0, 0, 0, 0, jst), VenueName: "仙台サンプラザ", AdminArea: "JP-04",
	})
	f := &fakeGemini{resp: jsonResponse(t, withEvents(
		phase(spTourA, "FC先行", "lottery", "2026-10-06T18:00", "2026-10-22T23:59"),
		spEventMiyagi, "01a05c6a-0000-7000-8000-000000000004"))}
	s := newTestTicketSaleSearcher(t, f, nil)
	got, err := s.SearchPublishedSales(context.Background(), in)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, []string{spEventMiyagi, "01a05c6a-0000-7000-8000-000000000004"}, got[0].EventIDs)
}

// @spec components/entity/ticket-sale/search-published-sales "Events not read"
func TestTicketSaleSearcher_ReportsUnreadEvents(t *testing.T) {
	t.Parallel()

	f := &fakeGemini{resp: jsonResponse(t,
		withEvents(phase(spTourA, "FC先行", "lottery", "2026-10-06T18:00", "2026-10-22T23:59"), spEventMiyagi),
		withEvents(phase(spTourA, "一般発売", "first_come", "2026-11-01T10:00", "2026-11-20T23:59")),
	)}
	s := newTestTicketSaleSearcher(t, f, nil)
	rec := &generationRecorder{}
	s.config.Reporter = rec
	got, err := s.SearchPublishedSales(context.Background(), spEventsInput())
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Len(t, rec.gens, 1)
	assert.Equal(t, 2, rec.gens[0].Sales.Kept)
	assert.Equal(t, 1, rec.gens[0].Sales.UnreadEvents)
}

// A sale whose pages name every show is stored naming no event, but its events
// were read, so it is not counted as unread.
func TestTicketSaleSearcher_EveryShowIsNotUnread(t *testing.T) {
	t.Parallel()

	f := &fakeGemini{resp: jsonResponse(t,
		withEvents(phase(spTourA, "FC先行", "lottery", "2026-10-06T18:00", "2026-10-22T23:59"), spEventMiyagi, spEventKanagawa, spEventFukuoka),
		withEvents(phase(spTourA, "一般発売", "first_come", "2026-11-01T10:00", "2026-11-20T23:59")),
	)}
	s := newTestTicketSaleSearcher(t, f, nil)
	rec := &generationRecorder{}
	s.config.Reporter = rec
	got, err := s.SearchPublishedSales(context.Background(), spEventsInput())
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Empty(t, got[0].EventIDs, "naming every show is stored as naming none")
	require.Len(t, rec.gens, 1)
	assert.Equal(t, 1, rec.gens[0].Sales.UnreadEvents, "only the sale the pages gave no event for")
}

// The 21:00 daily run reads the pages after the day's announcements.
func TestTicketSaleSearcher_SalesAtTheDailyRun(t *testing.T) {
	t.Parallel()

	daily := time.Date(2026, 10, 5, 21, 0, 0, 0, jst)
	search := func(t *testing.T, phases ...map[string]any) []*entity.DiscoveredTicketSale {
		t.Helper()
		s := newTestTicketSaleSearcher(t, &fakeGemini{resp: jsonResponse(t, phases...)}, nil)
		s.now = func() time.Time { return daily }
		got, err := s.SearchPublishedSales(context.Background(), spInput())
		require.NoError(t, err)
		return got
	}

	// @spec components/entity/ticket-sale/search-published-sales "Sale announced and opened the same day"
	t.Run("Sale announced and opened the same day", func(t *testing.T) {
		t.Parallel()
		got := search(t, phase(spTourA, "抽選", salesMethodLottery, "2026-10-05T12:00", "2026-10-10T23:59"))
		require.Len(t, got, 1)
		assert.Equal(t, spTourA, got[0].SeriesID)
		assert.Equal(t, entity.TicketSaleMethodLottery, got[0].Method)
		assert.True(t, time.Date(2026, 10, 5, 12, 0, 0, 0, jst).Equal(got[0].SaleStartTime), "start: got %s", got[0].SaleStartTime)
		assert.True(t, time.Date(2026, 10, 10, 23, 59, 0, 0, jst).Equal(got[0].SaleEndTime), "end: got %s", got[0].SaleEndTime)
	})

	// @spec components/entity/ticket-sale/search-published-sales "Sale closed"
	t.Run("Sale closed", func(t *testing.T) {
		t.Parallel()
		got := search(t, phase(spTourA, "先行受付", salesMethodLottery, "2026-10-01T12:00", "2026-10-04T23:59"))
		assert.Empty(t, got, "a presale that closed yesterday is discarded")
	})
}

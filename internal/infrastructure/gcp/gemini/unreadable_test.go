package gemini_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/gcp/gemini"
)

// A response that ends normally but cannot be read is asked for once more, in
// the form of the request the service accepted.
func TestSearch_RepeatsAnUnreadableResponse(t *testing.T) {
	t.Parallel()

	type answer struct {
		status int
		body   string
	}
	const twoShows = `{"series": [{"title": "Tour", "source_url": "https://example.com/tour", "events": [
		{"venue": "Hall A", "country": "JP", "admin_area": "", "local_date": "2026-03-01", "open_time": "", "start_time": ""},
		{"venue": "Hall B", "country": "JP", "admin_area": "", "local_date": "2026-03-02", "open_time": "", "start_time": ""}]}]}`
	var (
		readable = answer{http.StatusOK, geminiResponse(twoShows, "STOP")}
		cut      = answer{http.StatusOK, geminiResponse(twoShows[:len(twoShows)/2], "STOP")}
		mismatch = answer{http.StatusOK, geminiResponse(`{"series": "not an array"}`, "STOP")}
		noText   = answer{http.StatusOK, `{"candidates": [{"content": {"parts": [
			{"toolCall": {"toolType": "GOOGLE_SEARCH_WEB", "args": {"queries": ["Test Artist live"]}}}
		]}, "finishReason": "STOP"}]}`}
		invalid = answer{http.StatusBadRequest, errBody400}
		busy    = answer{http.StatusServiceUnavailable, errBody503}
	)
	tests := []struct {
		name    string
		answers []answer
		// toolReports says for each request whether it asked for the tool report.
		toolReports []bool
		errorKinds  []string
		wantErr     error
		invalidJSON bool
	}{
		{
			// @spec components/entity/concert/search "Broken response, then a readable one"
			name:        "Broken response, then a readable one",
			answers:     []answer{cut, readable},
			toolReports: []bool{true, true},
			errorKinds:  []string{"invalid_json", ""},
		},
		{
			// @spec components/entity/concert/search "Response without text, then a readable one"
			name:        "Response without text, then a readable one",
			answers:     []answer{noText, readable},
			toolReports: []bool{true, true},
			errorKinds:  []string{"no_text", ""},
		},
		{
			// @spec components/entity/concert/search "Two responses that cannot be read"
			name:        "Two responses that cannot be read",
			answers:     []answer{cut, mismatch, readable},
			toolReports: []bool{true, true},
			errorKinds:  []string{"invalid_json", "invalid_json"},
			wantErr:     apperr.ErrInternal,
			invalidJSON: true,
		},
		{
			name:        "no text twice",
			answers:     []answer{noText, noText, readable},
			toolReports: []bool{true, true},
			errorKinds:  []string{"no_text", "no_text"},
			wantErr:     apperr.ErrInternal,
		},
		{
			// @spec components/entity/concert/search "Busy at the second request"
			name:        "Busy at the second request",
			answers:     []answer{cut, busy, readable},
			toolReports: []bool{true, true},
			errorKinds:  []string{"invalid_json", "transient"},
			wantErr:     apperr.ErrUnavailable,
		},
		{
			// @spec components/entity/concert/search "Unreadable response to a request without the tool report"
			name:        "Unreadable response to a request without the tool report",
			answers:     []answer{invalid, cut, readable},
			toolReports: []bool{true, false, false},
			errorKinds:  []string{"invalid_request", "invalid_json", ""},
		},
		{
			// @spec components/entity/concert/search "Repeated request rejected as invalid"
			name:        "Repeated request rejected as invalid",
			answers:     []answer{cut, invalid, readable},
			toolReports: []bool{true, true, false},
			errorKinds:  []string{"invalid_json", "invalid_request", ""},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var (
				mu          sync.Mutex
				toolReports []bool
			)
			reporter := &recordingReporter{}
			s, _ := newTestSearcher(t, gemini.Config{IncludeServerSideToolInvocations: true, Reporter: reporter}, nil,
				func(n int32, body map[string]any) (int, string) {
					mu.Lock()
					defer mu.Unlock()
					_, has := body["toolConfig"]
					toolReports = append(toolReports, has)
					a := tt.answers[n-1]
					return a.status, a.body
				})

			got, md, err := s.SearchExt(context.Background(), &entity.Artist{Name: "Test Artist"}, nil, time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC))

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				assert.Empty(t, got)
			} else {
				require.NoError(t, err)
				assert.Equal(t, 2, entity.SumSeriesEvents(got))
			}
			mu.Lock()
			assert.Equal(t, tt.toolReports, toolReports)
			mu.Unlock()
			var errorKinds []string
			for _, r := range reporter.reported() {
				errorKinds = append(errorKinds, r.gen.ErrorKind)
			}
			assert.Equal(t, tt.errorKinds, errorKinds)
			require.NotNil(t, md.Grounded)
			assert.Equal(t, len(tt.toolReports), md.Grounded.RetryCount)
			assert.Equal(t, tt.invalidJSON, md.InvalidJSON)
		})
	}
}

// A caller that has given up gets no second request and its own error, not
// the lasting one of a broken response.
//
// @spec components/entity/concert/search "Unreadable response after the caller stopped"
func TestSearch_NoRepeatAfterTheCallerStopped(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	// The answer arrives although the caller has stopped by then.
	transport := &modelTransport{late: true, answer: func(int) (time.Duration, int, string) {
		cancel()
		return 0, http.StatusOK, geminiResponse(strings.TrimSuffix(oneShowBody, "}"), "STOP")
	}}
	s := newTierSearcher(t, gemini.Config{}, transport)

	_, err := s.Search(ctx, &entity.Artist{Name: "Test Artist"}, nil, time.Now())

	assert.ErrorIs(t, err, apperr.ErrCanceled)
	assert.Len(t, transport.sent(), 1)
}

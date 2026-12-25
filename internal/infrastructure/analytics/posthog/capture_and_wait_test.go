package posthog_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/infrastructure/analytics/posthog"
	"github.com/liverty-music/backend/internal/usecase"
)

// wireEvent is one event as PostHog receives it.
type wireEvent struct {
	Event      string         `json:"event"`
	UUID       string         `json:"uuid"`
	DistinctID string         `json:"distinct_id"`
	Timestamp  time.Time      `json:"timestamp"`
	Properties map[string]any `json:"properties"`
}

// captureEndpoint is PostHog's capture endpoint. answer gives the status and
// the result of every event of a request; an empty result leaves the event out
// of the answer.
type captureEndpoint struct {
	*httptest.Server
	mu       sync.Mutex
	requests int
	events   []wireEvent
}

func newCaptureEndpoint(t *testing.T, answer func(request int) (status int, result string)) *captureEndpoint {
	t.Helper()
	e := &captureEndpoint{}
	e.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		var body struct {
			Batch []wireEvent `json:"batch"`
		}
		assert.NoError(t, json.Unmarshal(raw, &body), "the request is plain JSON: %q", r.Header.Get("Content-Encoding"))
		e.mu.Lock()
		e.requests++
		e.events = append(e.events, body.Batch...)
		status, result := answer(e.requests)
		e.mu.Unlock()
		results := map[string]any{}
		for _, ev := range body.Batch {
			if result != "" {
				results[ev.UUID] = map[string]any{"result": result}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	t.Cleanup(e.Close)
	return e
}

func (e *captureEndpoint) received() (int, []wireEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.requests, append([]wireEvent(nil), e.events...)
}

func newWaitingClient(t *testing.T, host string) *posthog.AnalyticsClient {
	t.Helper()
	client, err := posthog.New(host, "phc_test", "workflow-worker", "v1", testLogger(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestAnalyticsClient_CaptureAndWait(t *testing.T) {
	t.Parallel()
	event := fanEvent(validUUID, usecase.EventOrderPaid, usecase.AnalyticsProperties{"order_id": "order-1"})

	t.Run("an accepted event arrives with its name, UUID, time and properties", func(t *testing.T) {
		t.Parallel()
		endpoint := newCaptureEndpoint(t, func(int) (int, string) { return http.StatusOK, "ok" })

		require.NoError(t, newWaitingClient(t, endpoint.URL).CaptureAndWait(context.Background(), event))

		_, got := endpoint.received()
		require.Len(t, got, 1)
		assert.Equal(t, string(usecase.EventOrderPaid), got[0].Event)
		assert.Equal(t, eventUUID, got[0].UUID)
		assert.Equal(t, validUUID, got[0].DistinctID)
		assert.True(t, eventTime.Equal(got[0].Timestamp), "the time of the fact: %s", got[0].Timestamp)
		assert.Equal(t, "order-1", got[0].Properties["order_id"])
	})

	refusals := []struct {
		name     string
		status   int
		result   string
		wantErr  error
		requests int
	}{
		{name: "accepted with a warning", status: http.StatusOK, result: "warning", requests: 1},
		{name: "the event is refused", status: http.StatusOK, result: "drop", wantErr: apperr.ErrInternal, requests: 1},
		{name: "the event is never stored", status: http.StatusOK, result: "retry", wantErr: apperr.ErrUnavailable, requests: 4},
		{name: "the request is refused", status: http.StatusUnauthorized, wantErr: apperr.ErrInternal, requests: 1},
		{name: "PostHog fails", status: http.StatusServiceUnavailable, wantErr: apperr.ErrUnavailable, requests: 4},
		{name: "too many requests", status: http.StatusTooManyRequests, wantErr: apperr.ErrUnavailable, requests: 4},
	}
	for _, tt := range refusals {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			endpoint := newCaptureEndpoint(t, func(int) (int, string) { return tt.status, tt.result })

			err := newWaitingClient(t, endpoint.URL).CaptureAndWait(context.Background(), event)

			assert.ErrorIs(t, err, tt.wantErr)
			requests, _ := endpoint.received()
			assert.Equal(t, tt.requests, requests)
		})
	}

	t.Run("nothing answers", func(t *testing.T) {
		t.Parallel()
		endpoint := newCaptureEndpoint(t, func(int) (int, string) { return http.StatusOK, "ok" })
		endpoint.Close()

		assert.ErrorIs(t, newWaitingClient(t, endpoint.URL).CaptureAndWait(context.Background(), event), apperr.ErrUnavailable)
	})

	t.Run("an answer that leaves the event out ends with the caller's wait", func(t *testing.T) {
		t.Parallel()
		endpoint := newCaptureEndpoint(t, func(int) (int, string) { return http.StatusOK, "" })
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		assert.ErrorIs(t, newWaitingClient(t, endpoint.URL).CaptureAndWait(ctx, event), apperr.ErrDeadlineExceeded)
	})

	t.Run("a caller that stops waiting gets Canceled", func(t *testing.T) {
		t.Parallel()
		endpoint := newCaptureEndpoint(t, func(int) (int, string) { return http.StatusOK, "" })
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(500*time.Millisecond, cancel)

		assert.ErrorIs(t, newWaitingClient(t, endpoint.URL).CaptureAndWait(ctx, event), apperr.ErrCanceled)
	})

	t.Run("the same event sent again after an outage keeps its UUID and time", func(t *testing.T) {
		t.Parallel()
		endpoint := newCaptureEndpoint(t, func(request int) (int, string) {
			if request <= 4 {
				return http.StatusBadGateway, ""
			}
			return http.StatusOK, "ok"
		})
		client := newWaitingClient(t, endpoint.URL)

		require.ErrorIs(t, client.CaptureAndWait(context.Background(), event), apperr.ErrUnavailable)
		require.NoError(t, client.CaptureAndWait(context.Background(), event))

		_, got := endpoint.received()
		require.Len(t, got, 5)
		for _, ev := range got {
			assert.Equal(t, eventUUID, ev.UUID)
			assert.True(t, eventTime.Equal(ev.Timestamp))
		}
	})

	t.Run("callers at the same time each get their own answer", func(t *testing.T) {
		t.Parallel()
		endpoint := newCaptureEndpoint(t, func(int) (int, string) { return http.StatusOK, "ok" })
		client := newWaitingClient(t, endpoint.URL)
		var wg sync.WaitGroup
		for i := range 10 {
			wg.Go(func() {
				e := event
				e.UUID = "019a0000-0000-7000-8000-0000000000" + string(rune('a'+i%6)) + string(rune('0'+i))
				assert.NoError(t, client.CaptureAndWait(context.Background(), e))
			})
		}
		wg.Wait()
		_, got := endpoint.received()
		assert.Len(t, got, 10)
	})
}

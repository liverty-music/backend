package httpx_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/pkg/httpx"
)

// The clock of these tests is fake: they wait the timeouts in no time.
func TestStallTransport(t *testing.T) {
	t.Parallel()
	const timeout = time.Minute

	// get requests the server through a StallTransport and reads the body,
	// waiting pause before each read.
	get := func(ctx context.Context, t *testing.T, h http.HandlerFunc, pause time.Duration) (string, error) {
		t.Helper()
		srv := httptest.NewTestServer(t, h)
		client := &http.Client{Transport: httpx.NewStallTransport(srv.Client().Transport, timeout)}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		require.NoError(t, err)
		resp, err := client.Do(req)
		if err != nil {
			return "", err
		}
		defer func() { _ = resp.Body.Close() }()
		var got []byte
		buf := make([]byte, 1)
		for {
			time.Sleep(pause)
			n, err := resp.Body.Read(buf)
			got = append(got, buf[:n]...)
			if err == io.EOF {
				return string(got), nil
			}
			if err != nil {
				return string(got), err
			}
		}
	}
	send := func(w http.ResponseWriter, s string) {
		_, _ = io.WriteString(w, s)
		_ = http.NewResponseController(w).Flush()
	}
	stall := func(r *http.Request) { <-r.Context().Done() }

	tests := []struct {
		name    string
		handler http.HandlerFunc
		// endAfter ends the caller's context; 0 leaves it open.
		endAfter time.Duration
		pause    time.Duration
		want     string
		wantErr  error
		wantTime time.Duration
	}{
		{
			name:     "no answer",
			handler:  func(_ http.ResponseWriter, r *http.Request) { stall(r) },
			wantErr:  httpx.ErrStalled,
			wantTime: timeout,
		},
		{
			name:     "a body that stops",
			handler:  func(w http.ResponseWriter, r *http.Request) { send(w, "ab"); stall(r) },
			want:     "ab",
			wantErr:  httpx.ErrStalled,
			wantTime: timeout,
		},
		{
			name: "a body slower in all than the timeout",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				for range 3 {
					time.Sleep(timeout - time.Second)
					send(w, "a")
				}
			},
			want:     "aaa",
			wantTime: 3 * (timeout - time.Second),
		},
		{
			name:     "a caller slower than the timeout",
			handler:  func(w http.ResponseWriter, _ *http.Request) { send(w, "ab") },
			pause:    2 * timeout,
			want:     "ab",
			wantTime: 3 * 2 * timeout,
		},
		{
			name:     "the caller's own end before the timeout",
			handler:  func(w http.ResponseWriter, r *http.Request) { send(w, "a"); stall(r) },
			endAfter: timeout / 2,
			want:     "a",
			wantErr:  context.DeadlineExceeded,
			wantTime: timeout / 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				if tt.endAfter > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tt.endAfter)
					defer cancel()
				}
				start := time.Now()

				got, err := get(ctx, t, tt.handler, tt.pause)

				assert.Equal(t, tt.want, got)
				if tt.wantErr != nil {
					assert.ErrorIs(t, err, tt.wantErr)
				} else {
					assert.NoError(t, err)
				}
				assert.Equal(t, tt.wantTime, time.Since(start))
			})
		})
	}
}

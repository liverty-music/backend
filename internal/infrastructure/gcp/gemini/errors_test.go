package gemini_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/liverty-music/backend/internal/infrastructure/gcp/gemini"
	"github.com/stretchr/testify/assert"
	"google.golang.org/genai"
)

func TestIsRetryable(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "401 Unauthorized is retryable (transient WI token refresh)",
			err:  genai.APIError{Code: http.StatusUnauthorized, Message: "unauthorized"},
			want: true,
		},
		{
			name: "408 Request Timeout is retryable",
			err:  genai.APIError{Code: http.StatusRequestTimeout, Message: "timeout"},
			want: true,
		},
		{
			name: "429 Too Many Requests is retryable",
			err:  genai.APIError{Code: http.StatusTooManyRequests, Message: "rate limited"},
			want: true,
		},
		{
			name: "500 Internal Server Error is retryable",
			err:  genai.APIError{Code: http.StatusInternalServerError, Message: "internal"},
			want: true,
		},
		{
			name: "502 Bad Gateway is retryable",
			err:  genai.APIError{Code: http.StatusBadGateway, Message: "bad gateway"},
			want: true,
		},
		{
			name: "503 Service Unavailable is retryable",
			err:  genai.APIError{Code: http.StatusServiceUnavailable, Message: "unavailable"},
			want: true,
		},
		{
			name: "504 Gateway Timeout is retryable (each retry uses fresh context)",
			err:  genai.APIError{Code: http.StatusGatewayTimeout, Message: "timeout"},
			want: true,
		},
		{
			// Observed in prod on 2026-09-30 (AI Studio monthly cap).
			name: "429 that names a reached spending cap is not retryable",
			err: genai.APIError{
				Code:    http.StatusTooManyRequests,
				Status:  "RESOURCE_EXHAUSTED",
				Message: "Your project has exceeded its monthly spending cap. Please go to AI Studio to manage your project spend cap.",
			},
			want: false,
		},
		{
			// Observed in prod on 2026-11-27: it names the cap, but each search
			// it refused got an answer on a later attempt.
			name: "429 that is temporarily rate-limited before the spending cap is retryable",
			err: genai.APIError{
				Code:    http.StatusTooManyRequests,
				Status:  "RESOURCE_EXHAUSTED",
				Message: "Your project is temporarily rate-limited to prevent exceeding its monthly spending cap. Please raise your project spend cap or wait before retrying.",
			},
			want: true,
		},
		{
			// Observed in prod on 2026-11-30: the Cloud Billing spend cap.
			name: "403 of the Cloud Billing spend cap is not retryable",
			err:  genai.APIError{Code: http.StatusForbidden, Status: "PERMISSION_DENIED", Message: "Permission denied on the service."},
			want: false,
		},
		{
			// Not observed: a forum report; the docs say 402 for this.
			name: "429 that says credits are depleted is not retryable",
			err:  genai.APIError{Code: http.StatusTooManyRequests, Status: "RESOURCE_EXHAUSTED", Message: "Your prepayment credits are depleted."},
			want: false,
		},
		{
			// The documented spend-based rate limit passes within minutes.
			name: "429 spend rate limit of a 10-minute window is retryable",
			err:  genai.APIError{Code: http.StatusTooManyRequests, Status: "RESOURCE_EXHAUSTED", Message: "Spend rate limit exceeded, retry later"},
			want: true,
		},
		{
			name: "499 Client Cancelled is not retryable (Gemini server-side cancel)",
			err:  genai.APIError{Code: 499, Message: "cancelled"},
			want: false,
		},
		{
			name: "400 Bad Request is not retryable",
			err:  genai.APIError{Code: http.StatusBadRequest, Message: "bad request"},
			want: false,
		},
		{
			name: "context.DeadlineExceeded is not retryable",
			err:  context.DeadlineExceeded,
			want: false,
		},
		{
			name: "context.Canceled is not retryable",
			err:  context.Canceled,
			want: false,
		},
		{
			name: "wrapped non-API error is not retryable",
			err:  fmt.Errorf("wrapped: %w", fmt.Errorf("some error")),
			want: false,
		},
		{
			name: "nil error is not retryable",
			err:  nil,
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := gemini.IsRetryable(tt.err)
			assert.Equal(t, tt.want, got)
		})
	}
}

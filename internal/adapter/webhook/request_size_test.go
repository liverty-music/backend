package webhook_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/adapter/webhook"
	"github.com/liverty-music/backend/internal/infrastructure/server"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/config"
)

// A notice from the payment provider is read up to 1 MiB.
func TestStripeWebhook_NoticeSize(t *testing.T) {
	t.Parallel()
	const secret = "whsec_test_size"
	// deliver sends a signed notice padded to size bytes to the webhook server
	// and returns the status and the number of events handled.
	deliver := func(t *testing.T, size int) (int, int) {
		t.Helper()
		handled := 0
		svc := &stubWebhookSvc{handleFn: func(context.Context, usecase.StripeWebhookEvent) error { handled++; return nil }}
		srv := server.NewWebhookServer(config.WebhookSettings{MaxRequestBytes: 1 << 20}, newTestLoggerWH(t), map[string]http.Handler{
			"/stripe-webhook": webhook.NewStripeWebhookHandler(secret, svc, newTestLoggerWH(t)),
		})
		body, signature := signedBody(t, map[string]any{
			"id": "evt_size", "object": "event", "type": "payment_intent.succeeded",
			"data": map[string]any{"object": map[string]any{
				"id": "pi_charged", "object": "payment_intent", "status": "succeeded",
				"description": strings.Repeat("a", size),
			}},
		}, secret)
		require.Greater(t, len(body), size)
		req := httptest.NewRequest(http.MethodPost, "/stripe-webhook", bytes.NewReader(body))
		req.Header.Set("Stripe-Signature", signature)
		w := httptest.NewRecorder()

		srv.Handler().ServeHTTP(w, req)

		return w.Code, handled
	}

	// @spec components/adapter/fan/api/webhook/payment-events "Notice too large"
	t.Run("refuses a notice of 2 MiB and handles nothing", func(t *testing.T) {
		t.Parallel()
		status, handled := deliver(t, 2<<20)

		assert.Equal(t, http.StatusTooManyRequests, status)
		assert.Zero(t, handled)
	})

	// @spec components/adapter/fan/api/webhook/payment-events "Ordinary notice"
	t.Run("applies an authentic notice of 30 KiB", func(t *testing.T) {
		t.Parallel()
		status, handled := deliver(t, 30<<10)

		assert.Equal(t, http.StatusOK, status)
		assert.Equal(t, 1, handled)
	})
}

// Every path of the webhook server answers a body over its limit the same way,
// before it looks at a signature.
func TestWebhookServer_RefusesATooLargeBodyOnEveryPath(t *testing.T) {
	t.Parallel()
	logger := newTestLoggerWH(t)
	handlers := map[string]http.Handler{
		"/pre-access-token":      webhook.NewPreAccessTokenHandler(nil, logger),
		"/account-login-event":   webhook.NewLoginEventHandler("key", nil, logger),
		"/passkey-event":         webhook.NewPasskeyEventHandler("key", "org", nil, logger),
		"/refuse-password-setup": webhook.NewPasswordSetupRefusalHandler("key", logger),
		"/stripe-webhook":        webhook.NewStripeWebhookHandler("whsec_key", &stubWebhookSvc{}, logger),
	}
	srv := server.NewWebhookServer(config.WebhookSettings{MaxRequestBytes: 1 << 20}, logger, handlers)

	for path := range handlers {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			w := httptest.NewRecorder()

			srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(strings.Repeat("a", 2<<20))))

			assert.Equal(t, http.StatusTooManyRequests, w.Code)
		})
	}
}

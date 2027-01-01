package di_test

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	stripewh "github.com/stripe/stripe-go/v87/webhook"
	"github.com/zitadel/zitadel-go/v3/pkg/actions"

	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/pkg/config"
)

// The webhook server answers an event it finds no free connection for with 500,
// so that its sender delivers it again.
func TestWebhookServer_EventFindsNoFreeConnection(t *testing.T) {
	t.Parallel()
	// @spec components/infrastructure/backend/process/request-time-limits "Event finds no free connection"
	ctx := context.Background()
	const key = "signing-key"
	db := newAPIPool(t, 1)
	logger, err := logging.New()
	require.NoError(t, err)
	cfg := &config.ServerConfig{}
	cfg.Environment = "local"
	cfg.EmailVerification.CodeKey = base64.StdEncoding.EncodeToString(make([]byte, 32))
	cfg.JWT.Issuer = "http://127.0.0.1:1"
	cfg.JWT.JWKSRefreshInterval = time.Hour
	cfg.Stripe.WebhookSigningSecret = key
	cfg.Webhook = config.WebhookSettings{LoginEventSigningKey: key, PasskeyEventSigningKey: key, ProductOrgID: "product-org"}
	srv, err := di.APIWebhookServer(ctx, cfg, db, logger)
	require.NoError(t, err)
	handler := srv.Handler()

	held, err := db.Pool.Acquire(ctx)
	require.NoError(t, err)
	t.Cleanup(held.Release)

	// Each event of the webhook server that needs the database, signed as its
	// sender signs it.
	zitadel := func(body []byte) (string, string) {
		return actions.SigningHeader, actions.ComputeSignatureHeader(time.Now(), body, key)
	}
	events := []struct {
		path string
		body string
		sign func(body []byte) (header, value string)
	}{
		{
			path: "/stripe-webhook",
			body: `{"id":"evt_1","object":"event","type":"charge.refunded","data":{"object":{"id":"ch_1","payment_intent":"pi_1"}}}`,
			sign: func(body []byte) (string, string) {
				now := time.Now()
				return "Stripe-Signature", fmt.Sprintf("t=%d,v1=%s", now.Unix(), hex.EncodeToString(stripewh.ComputeSignature(now, body, key)))
			},
		},
		{
			path: "/account-login-event",
			body: `{"event_type":"session.user.checked","event_payload":{"userID":"zitadel-fan-1"}}`,
			sign: zitadel,
		},
		{
			path: "/passkey-event",
			body: `{"aggregateID":"zitadel-fan-1","resourceOwner":"product-org","event_type":"user.human.passwordless.token.removed","event_payload":{"webAuthNTokenId":"token-1"}}`,
			sign: zitadel,
		},
	}
	for _, event := range events {
		t.Run(event.path, func(t *testing.T) {
			t.Parallel()
			// The sender's own time, far over the limit on the wait.
			ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, event.path, strings.NewReader(event.body))
			req.Header.Set(event.sign([]byte(event.body)))
			res := httptest.NewRecorder()
			start := time.Now()

			handler.ServeHTTP(res, req)

			assert.Equal(t, http.StatusInternalServerError, res.Code)
			assert.InDelta(t, 3*time.Second, time.Since(start), float64(1500*time.Millisecond))
		})
	}
}

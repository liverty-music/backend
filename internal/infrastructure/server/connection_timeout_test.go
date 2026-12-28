package server_test

import (
	"context"
	"io"
	"maps"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kelseyhightower/envconfig"
	"github.com/liverty-music/backend/internal/adapter/webhook"
	"github.com/liverty-music/backend/internal/infrastructure/server"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	stripewh "github.com/stripe/stripe-go/v87/webhook"
)

// loadBalancerBackendKeepAlive is how long the Google Cloud Application Load
// Balancer in front of the fan API keeps an idle connection to it. It cannot be
// configured, and a backend must keep idle connections longer than this:
// https://docs.cloud.google.com/load-balancing/docs/https/request-distribution
// ("Backend HTTP keepalive timeout").
const loadBalancerBackendKeepAlive = 600 * time.Second

// deployedServerSettings returns the settings a deployed API server runs with:
// the defaults, since no environment overrides the connection timeouts.
func deployedServerSettings(t *testing.T) config.ServerSettings {
	t.Helper()
	var cfg config.ServerSettings
	require.NoError(t, envconfig.Process("", &cfg))
	cfg.Host = "127.0.0.1"
	return cfg
}

// serve serves hs, its timeouts included, on a free port and returns its URL.
func serve(t *testing.T, hs *http.Server) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = hs.Serve(l) }()
	t.Cleanup(func() { _ = hs.Close() })
	return "http://" + l.Addr().String()
}

// postInTwoParts posts the JSON body to url in two halves, the second one sent
// pause after the first, as on a weak mobile network. A negative pause never
// sends the second half. A server that is still waiting after 15 seconds fails
// the test.
func postInTwoParts(t *testing.T, url, payload string, header http.Header, protocols *http.Protocols, pause time.Duration) (int, string) {
	t.Helper()
	body, writer := io.Pipe()
	done := make(chan struct{})
	t.Cleanup(func() { close(done); _ = writer.Close() })
	go func() {
		if _, err := writer.Write([]byte(payload[:len(payload)/2])); err != nil {
			return
		}
		var send <-chan time.Time
		if pause >= 0 {
			send = time.After(pause)
		}
		select {
		case <-send:
			_, _ = writer.Write([]byte(payload[len(payload)/2:]))
			_ = writer.Close()
		case <-done:
		}
	}()

	// The transport does not return while it reads the body, so the deadline
	// closes the body too.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	context.AfterFunc(ctx, func() { _ = writer.CloseWithError(context.Cause(ctx)) })
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, body)
	require.NoError(t, err)
	maps.Copy(req.Header, header)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: &http.Transport{Protocols: protocols}}
	t.Cleanup(client.CloseIdleConnections)
	res, err := client.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	got, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return res.StatusCode, strings.TrimSpace(string(got))
}

// TestConnectServer_SlowRequestBody verifies that the API server waits for a
// request body that arrives slowly, and still gives up on one that never
// finishes. The load balancer reaches the server with HTTP/2 without TLS;
// HTTP/1.1 is checked too.
func TestConnectServer_SlowRequestBody(t *testing.T) {
	t.Parallel()

	h2c := new(http.Protocols)
	h2c.SetUnencryptedHTTP2(true)
	http1 := new(http.Protocols)
	http1.SetHTTP1(true)
	noError := func() error { return nil }

	for name, protocols := range map[string]*http.Protocols{"HTTP/2": h2c, "HTTP/1.1": http1} {
		t.Run("answer a call whose body takes longer than a second over "+name, func(t *testing.T) {
			// @spec components/infrastructure/backend/process/request-time-limits "Body slower than one second"
			t.Parallel()
			srv := newChainServer(t, deployedServerSettings(t), noError)
			url := serve(t, server.HTTPServer(srv))

			status, body := postInTwoParts(t, url+chainPublicProcedure, "{}", nil, protocols, 1500*time.Millisecond)

			assert.Equal(t, http.StatusOK, status, body)
		})

		t.Run("give up on a body that never finishes over "+name, func(t *testing.T) {
			// @spec components/infrastructure/backend/process/request-time-limits "Body that never finishes"
			t.Parallel()
			cfg := deployedServerSettings(t)
			cfg.ReadTimeout = 200 * time.Millisecond
			srv := newChainServer(t, cfg, noError)
			url := serve(t, server.HTTPServer(srv))

			start := time.Now()
			status, body := postInTwoParts(t, url+chainPublicProcedure, "{}", nil, protocols, -1)

			// 504 over HTTP/2; over HTTP/1.1 the expired read also cancels the
			// request, and the handler timeout answers 503.
			assert.Contains(t, []int{http.StatusGatewayTimeout, http.StatusServiceUnavailable}, status, body)
			assert.Less(t, time.Since(start), 5*time.Second)
		})
	}

	t.Run("bound the body by the call's own limit", func(t *testing.T) {
		t.Parallel()
		cfg := deployedServerSettings(t)

		assert.Equal(t, cfg.HandlerTimeout, cfg.ReadTimeout)
	})
}

// refusedStripeEvents fails the test when an event is dispatched.
type refusedStripeEvents struct{ t *testing.T }

func (r refusedStripeEvents) HandleEvent(context.Context, usecase.StripeWebhookEvent) error {
	r.t.Error("an event whose body never finished was processed")
	return nil
}

// TestWebhookServer_SlowRequestBody verifies that the webhook server gives up
// on an event whose body never finishes, without processing it.
func TestWebhookServer_SlowRequestBody(t *testing.T) {
	// @spec components/infrastructure/backend/process/request-time-limits "Event whose body never finishes"
	t.Parallel()
	logger, err := logging.New()
	require.NoError(t, err)
	var cfg config.WebhookSettings
	require.NoError(t, envconfig.Process("", &cfg))

	t.Run("answer with an error and process nothing", func(t *testing.T) {
		t.Parallel()
		short := cfg
		short.ReadTimeout = 200 * time.Millisecond
		// The signature covers the whole event, so only the missing half keeps
		// the event from being processed.
		signed := stripewh.GenerateTestSignedPayload(&stripewh.UnsignedPayload{
			Payload: []byte(`{"id":"evt_1","type":"payout.paid","data":{"object":{}}}`),
			Secret:  "whsec_test",
		})
		handler := webhook.NewStripeWebhookHandler("whsec_test", refusedStripeEvents{t}, logger)
		srv := server.NewWebhookServer(short, logger, map[string]http.Handler{"/stripe-webhook": handler})
		url := serve(t, server.WebhookHTTPServer(srv))
		http1 := new(http.Protocols)
		http1.SetHTTP1(true)

		start := time.Now()
		status, body := postInTwoParts(t, url+"/stripe-webhook", string(signed.Payload),
			http.Header{"Stripe-Signature": {signed.Header}}, http1, -1)

		assert.Equal(t, http.StatusBadRequest, status, body)
		assert.Less(t, time.Since(start), 5*time.Second)
	})

	t.Run("wait 5 seconds for the body when deployed", func(t *testing.T) {
		t.Parallel()

		assert.Equal(t, 5*time.Second, cfg.ReadTimeout)
	})
}

// TestServers_IdleConnections verifies that the servers the load balancer
// reaches keep an idle connection longer than the load balancer does. A server
// that closes first can close a connection the load balancer is about to send
// a request on, and the caller receives 502.
func TestServers_IdleConnections(t *testing.T) {
	// @spec components/infrastructure/backend/process/request-time-limits "Request on a connection that was idle"
	t.Parallel()
	logger, err := logging.New()
	require.NoError(t, err)
	var webhookCfg config.WebhookSettings
	require.NoError(t, envconfig.Process("", &webhookCfg))

	api := newChainServer(t, deployedServerSettings(t), func() error { return nil })
	webhook := server.NewWebhookServer(webhookCfg, logger, nil)

	assert.Greater(t, server.HTTPServer(api).IdleTimeout, loadBalancerBackendKeepAlive, "API server")
	assert.Greater(t, server.WebhookHTTPServer(webhook).IdleTimeout, loadBalancerBackendKeepAlive, "webhook server")
}

package server

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-logging/logging"
)

// WebhookServer is a dedicated HTTP server for the calls of external systems:
// Zitadel Actions v2 and Stripe's webhook events.
//
// It listens on a separate port from the Connect-RPC server so the webhook
// paths are absent from the public Connect-RPC listener. The Kubernetes
// Service `fan-api-webhook-svc` targets it. Zitadel calls it inside the
// cluster; the load balancer routes only `/stripe-webhook` to it from the
// internet, so every other path stays reachable only inside the cluster.
//
// The listener has NO authn.Middleware: each handler verifies its request
// itself, by the JWT it carries or by the signature over its body.
type WebhookServer struct {
	server  *http.Server
	logger  *logging.Logger
	address string
}

// NewWebhookServer registers the given handlers on a new mux and wraps it
// with sensible HTTP server defaults. `handlers` maps URL path → handler.
func NewWebhookServer(
	cfg config.WebhookSettings,
	logger *logging.Logger,
	handlers map[string]http.Handler,
) *WebhookServer {
	mux := http.NewServeMux()
	for path, handler := range handlers {
		mux.Handle(path, limitBody(handler, cfg.MaxRequestBytes))
	}

	address := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	return &WebhookServer{
		server: &http.Server{
			Addr:              address,
			Handler:           mux,
			ReadHeaderTimeout: cfg.ReadHeaderTimeout,
			ReadTimeout:       cfg.ReadTimeout,
			IdleTimeout:       cfg.IdleTimeout,
		},
		logger:  logger,
		address: address,
	}
}

// limitBody lets next read at most limit bytes of a call's body: reading past
// it fails with an [http.MaxBytesError], which the handlers answer with 429
// (ResourceExhausted), and the rest is not read. Without a configured limit the
// body is not limited.
func limitBody(next http.Handler, limit int64) http.Handler {
	if limit <= 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		next.ServeHTTP(w, r)
	})
}

// Handler returns what serves the requests of the server: the handlers on
// their paths.
func (s *WebhookServer) Handler() http.Handler { return s.server.Handler }

// Start begins listening. Blocks until the server is stopped; returns
// http.ErrServerClosed on graceful shutdown.
func (s *WebhookServer) Start() error {
	s.logger.Info(context.Background(), fmt.Sprintf("Webhook Server starting on %s", s.address))
	return s.server.ListenAndServe()
}

// webhookDrainTimeout bounds how long Shutdown waits for in-flight webhook
// calls to complete before killing the server. Webhook handlers are fast
// (single DB-free JWT verify + JSON encode), so 10s is generous.
const webhookDrainTimeout = 10 * time.Second

// Close gracefully stops the server. Implements io.Closer so the server can
// be registered with the shutdown package's Drain phase alongside the
// Connect-RPC server.
func (s *WebhookServer) Close() error {
	if s.server == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), webhookDrainTimeout)
	defer cancel()
	s.logger.Info(ctx, "draining Webhook server", slog.Duration("timeout", webhookDrainTimeout))
	return s.server.Shutdown(ctx)
}

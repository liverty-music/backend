package server

import "net/http"

// IdentityProviderUnreachable exposes identityProviderUnreachable for testing.
var IdentityProviderUnreachable = identityProviderUnreachable

// HTTPServer exposes the http.Server a ConnectServer listens with, so a test
// can serve it, timeouts included, on a listener of its own.
func HTTPServer(s *ConnectServer) *http.Server { return s.server }

// WebhookHTTPServer is HTTPServer for a WebhookServer.
func WebhookHTTPServer(s *WebhookServer) *http.Server { return s.server }

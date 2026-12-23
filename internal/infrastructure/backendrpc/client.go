// Package backendrpc calls the backend processes that are reached only inside
// the cluster (the identity service, the series image process) over Connect.
package backendrpc

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/otelconnect"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// NewClient returns a Connect client for baseURL (e.g. http://identity:9100)
// that speaks HTTP/2 without TLS: the process is reached only inside the
// cluster.
func NewClient(baseURL string, opts ...connecthttp.Option) *connect.Client {
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	httpClient := &http.Client{Transport: &http.Transport{Protocols: p}}
	// otelconnect fails only on invalid options, and none are passed; on
	// failure the client calls without tracing rather than not at all.
	var interceptors []connect.ClientInterceptor
	if tracing, err := otelconnect.NewClientInterceptor(); err == nil {
		interceptors = append(interceptors, tracing)
	}
	return connect.NewClient(connecthttp.NewTransport(httpClient, baseURL, opts...), interceptors...)
}

// ToAppErr maps the error of a call to the apperr code it carries. The message
// of a client error (e.g. the owner identity's user name in use) is kept; a
// process that cannot be reached is Unavailable.
func ToAppErr(err error, msg string, attrs ...slog.Attr) error {
	var connectErr *connect.Error
	if !errors.As(err, &connectErr) {
		return apperr.Wrap(err, codes.Unavailable, msg, attrs...)
	}
	code := codes.Code(connectErr.Code())
	if !code.IsServerError() && connectErr.Message() != "" {
		// The message is one that apperr ended with the code in the called
		// process; New adds it back, and wrapping would also append the cause.
		return apperr.New(code, strings.TrimSuffix(connectErr.Message(), " ("+code.String()+")"), attrs...)
	}
	return apperr.Wrap(err, code, msg, attrs...)
}

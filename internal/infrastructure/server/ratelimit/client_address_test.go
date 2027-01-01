package ratelimit_test

import (
	"bytes"
	"context"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/liverty-music/backend/internal/infrastructure/server/ratelimit"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testLogger returns a logger whose entries no test reads.
func testLogger(t *testing.T) *logging.Logger {
	t.Helper()
	logger, err := logging.New(logging.WithWriter(&bytes.Buffer{}))
	require.NoError(t, err)
	return logger
}

// clientAddressOf returns the client address of a call that arrives on a
// connection from peer with the request headers, and what the call logs.
func clientAddressOf(t *testing.T, peer string, headers map[string]string) (string, string) {
	t.Helper()
	var logs bytes.Buffer
	logger, err := logging.New(logging.WithWriter(&logs), logging.WithFormat(logging.FormatJSON))
	require.NoError(t, err)

	var address string
	server := connect.NewServer()
	server.Register(connect.Method{Spec: unarySpec, Handler: func(ctx context.Context, _ connect.Spec, _ connect.ServerStream) error {
		address = ratelimit.ClientAddress(ctx, logger)
		return nil
	}})
	info := &connect.CallInfo{PeerAddr: peer}
	for key, value := range headers {
		info.RequestHeader().Set(key, value)
	}
	require.NoError(t, server.Call(t.Context(), unaryProcedure, info, nil))
	return address, logs.String()
}

// loadBalanced returns the headers of a request that came through the load
// balancer with the values of X-Client-Address, when there is one.
func loadBalanced(clientAddress ...string) map[string]string {
	headers := map[string]string{
		"Via":             "1.1 google",
		"X-Forwarded-For": "192.0.2.1,203.0.113.5," + loadBalancerAddress,
		"X-Real-Ip":       "192.0.2.2",
	}
	for _, value := range clientAddress {
		headers["X-Client-Address"] = value
	}
	return headers
}

func TestClientAddress(t *testing.T) {
	t.Parallel()

	// proxy is the connection every request through the load balancer arrives on.
	const proxy = "10.0.0.2:41000"

	// @spec components/infrastructure/backend/process/client-address "Two callers behind the load balancer"
	t.Run("take the address the load balancer wrote for each of two callers", func(t *testing.T) {
		t.Parallel()
		for _, want := range []string{"203.0.113.5", "203.0.113.9"} {
			got, logs := clientAddressOf(t, proxy, loadBalanced(want))
			assert.Equal(t, want, got)
			assert.Empty(t, logs)
		}
	})

	t.Run("take an IPv6 address", func(t *testing.T) {
		t.Parallel()
		got, _ := clientAddressOf(t, proxy, loadBalanced("2001:db8::7"))
		assert.Equal(t, "2001:db8::7", got)
	})

	// @spec components/infrastructure/backend/process/client-address "Request that did not pass the load balancer"
	t.Run("take the address of the connection for a request without the header", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name string
			peer string
			want string
		}{
			{name: "IPv4 with a port", peer: "10.0.0.7:51000", want: "10.0.0.7"},
			{name: "IPv6 with a port", peer: "[2001:db8::1]:51000", want: "2001:db8::1"},
			{name: "no port", peer: "10.0.0.7", want: "10.0.0.7"},
		}
		for _, tt := range tests {
			got, logs := clientAddressOf(t, tt.peer, nil)
			assert.Equal(t, tt.want, got, tt.name)
			assert.Empty(t, logs, "%s: nothing is wrong with such a request", tt.name)
		}
	})

	t.Run("take the address of the connection for a value that is not an IP address, and log an error behind the load balancer", func(t *testing.T) {
		t.Parallel()
		got, logs := clientAddressOf(t, proxy, loadBalanced("{client_ip_address}"))

		assert.Equal(t, "10.0.0.2", got)
		assert.Contains(t, logs, `"level":"ERROR"`)
		assert.Contains(t, logs, `"x_client_address":"{client_ip_address}"`)
	})

	t.Run("log an error for a request through the load balancer without the header", func(t *testing.T) {
		t.Parallel()
		got, logs := clientAddressOf(t, proxy, loadBalanced())

		assert.Equal(t, "10.0.0.2", got)
		assert.Contains(t, logs, `"level":"ERROR"`)
	})

	// @spec components/infrastructure/backend/process/client-address "Header missing behind the load balancer"
	t.Run("log an error when a call without a sign-in is counted and holds no client address", func(t *testing.T) {
		t.Parallel()
		var logs bytes.Buffer
		logger, err := logging.New(logging.WithWriter(&logs), logging.WithFormat(logging.FormatJSON))
		require.NoError(t, err)
		limiter := newTestLimiter()
		t.Cleanup(func() { assert.NoError(t, limiter.Close()) })
		server := connect.NewServer(ratelimit.NewInterceptor(limiter, logger))
		server.Register(connect.Method{Spec: unarySpec, Handler: func(context.Context, connect.Spec, connect.ServerStream) error {
			return nil
		}})
		info := &connect.CallInfo{PeerAddr: proxy}
		for key, value := range loadBalanced() {
			info.RequestHeader().Set(key, value)
		}

		require.NoError(t, server.Call(t.Context(), unaryProcedure, info, nil))

		assert.Contains(t, logs.String(), `"level":"ERROR"`)
		assert.Contains(t, logs.String(), "holds no client address")
	})

	t.Run("not log an error for a value that is not an IP address on a request that did not pass the load balancer", func(t *testing.T) {
		t.Parallel()
		got, logs := clientAddressOf(t, "10.0.0.7:51000", map[string]string{"X-Client-Address": "nonsense"})

		assert.Equal(t, "10.0.0.7", got)
		assert.Empty(t, logs)
	})
}

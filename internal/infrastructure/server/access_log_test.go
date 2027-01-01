package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	userv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/user/v1/userv1connect"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/liverty-music/backend/internal/adapter/rpc"
	"github.com/liverty-music/backend/internal/infrastructure/auth"
	authmocks "github.com/liverty-music/backend/internal/infrastructure/auth/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/server"
	"github.com/liverty-music/backend/internal/infrastructure/server/ratelimit"
	usecasemocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// @spec components/infrastructure/backend/process/client-address "Forged address"
func TestConnectServer_AccessLogRecordsClientAddress(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	logger, err := logging.New(logging.WithWriter(&logs), logging.WithFormat(logging.FormatJSON))
	require.NoError(t, err)

	userUC := usecasemocks.NewMockUserUseCase(t)
	userUC.EXPECT().RequestPasskeyRecovery(mock.Anything, mock.Anything).Return().Once()
	handler := func(s *connect.Server) {
		userv1connect.RegisterUserServiceHandler(s, rpc.NewUserHandler(userUC, nil, logger))
	}
	authFunc := auth.NewAuthFunc(authmocks.NewMockTokenValidator(t), auth.FanPublicProcedures())
	srv := server.NewConnectServer(testServerSettings(fanOrigin), logger, authFunc, newTestRateLimiter(t), unusedHealthHandler, nil, nil, handler)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	client := userv1connect.NewUserServiceClient(connect.NewClient(connecthttp.NewTransport(ts.Client(), ts.URL)))

	_, req := passkeyRecoveryRequest("fan@example.com", "203.0.113.5")
	ctx := throughLoadBalancer(context.Background(), "203.0.113.5")
	ctx = withHeader(ctx, "X-Forwarded-For", "192.0.2.1,203.0.113.5,198.51.100.1")
	_, err = client.RequestPasskeyRecovery(ctx, req)
	require.NoError(t, err)
	ts.Close() // waits for the handler, so its entry is written

	entries := accessLogEntries(t, &logs)
	require.Len(t, entries, 1)
	assert.Equal(t, "203.0.113.5", entries[0].Headers["x_client_address"])
}

// @spec components/infrastructure/fan/api/server/rate-limiting "Rate-limited request is traced and logged"
func TestConnectServer_RateLimitedCallIsTracedAndLogged(t *testing.T) {
	// Not parallel: it replaces the process's tracer provider.
	recorder := tracetest.NewSpanRecorder()
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	t.Cleanup(func() { otel.SetTracerProvider(previous) })
	var logs bytes.Buffer
	logger, err := logging.New(logging.WithWriter(&logs), logging.WithFormat(logging.FormatJSON))
	require.NoError(t, err)
	// One call, and no other for longer than the test runs.
	rateLimiter := ratelimit.NewLimiter(ratelimit.Config{AuthRPS: 0.001, AuthBurst: 1, AnonRPS: 0.001, AnonBurst: 1}, time.Minute, time.Now)
	t.Cleanup(func() { _ = rateLimiter.Close() })

	userUC := usecasemocks.NewMockUserUseCase(t)
	userUC.EXPECT().RequestPasskeyRecovery(mock.Anything, mock.Anything).Return().Once()
	handler := func(s *connect.Server) {
		userv1connect.RegisterUserServiceHandler(s, rpc.NewUserHandler(userUC, nil, logger))
	}
	authFunc := auth.NewAuthFunc(authmocks.NewMockTokenValidator(t), auth.FanPublicProcedures())
	srv := server.NewConnectServer(testServerSettings(fanOrigin), logger, authFunc, rateLimiter, unusedHealthHandler, nil, nil, handler)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	client := userv1connect.NewUserServiceClient(connect.NewClient(connecthttp.NewTransport(ts.Client(), ts.URL)))

	_, err = client.RequestPasskeyRecovery(passkeyRecoveryRequest("fan@example.com", "203.0.113.5"))
	require.NoError(t, err)
	_, err = client.RequestPasskeyRecovery(passkeyRecoveryRequest("fan@example.com", "203.0.113.5"))
	require.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(err))
	ts.Close() // waits for the handlers, so their entries are written

	entries := accessLogEntries(t, &logs)
	require.Len(t, entries, 2, "the refused call has its own entry")
	assert.Equal(t, "ok", entries[0].Status)
	assert.Equal(t, "resource_exhausted", entries[1].Status)
	assert.Equal(t, "203.0.113.5", entries[1].Headers["x_client_address"])

	spans := recorder.Ended()
	require.Len(t, spans, 2)
	assert.Contains(t, spans[1].Attributes(), attribute.String("rpc.response.status_code", "RESOURCE_EXHAUSTED"))
}

// accessLogEntry is the part of an access log entry the tests read.
type accessLogEntry struct {
	Msg     string         `json:"msg"`
	Status  string         `json:"status"`
	Headers map[string]any `json:"headers"`
}

// accessLogEntries returns the access log entries of a server's JSON log.
func accessLogEntries(t *testing.T, logs *bytes.Buffer) []accessLogEntry {
	t.Helper()
	var entries []accessLogEntry
	for line := range strings.Lines(logs.String()) {
		var entry accessLogEntry
		require.NoError(t, json.Unmarshal([]byte(line), &entry))
		if entry.Msg == "access log" {
			entries = append(entries, entry)
		}
	}
	return entries
}

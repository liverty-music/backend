package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	userv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/user/v1/userv1connect"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/liverty-music/backend/internal/adapter/rpc"
	"github.com/liverty-music/backend/internal/infrastructure/auth"
	authmocks "github.com/liverty-music/backend/internal/infrastructure/auth/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/server"
	usecasemocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// @spec components/infrastructure/backend/process/client-address "Forged address"
func TestConnectServer_AccessLogRecordsClientAddress(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	logger, err := logging.New(logging.WithWriter(&logs), logging.WithFormat(logging.FormatJSON))
	require.NoError(t, err)

	userUC := usecasemocks.NewMockUserUseCase(t)
	userUC.EXPECT().VerifyEmail(mock.Anything, mock.Anything, mock.Anything).Return(nil).Once()
	handler := func(s *connect.Server) {
		userv1connect.RegisterUserServiceHandler(s, rpc.NewUserHandler(userUC, nil, logger))
	}
	authFunc := auth.NewAuthFunc(authmocks.NewMockTokenValidator(t), auth.FanPublicProcedures())
	srv := server.NewConnectServer(testServerSettings(fanOrigin), logger, authFunc, newTestRateLimiter(t), unusedHealthHandler, nil, nil, handler)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	client := userv1connect.NewUserServiceClient(connect.NewClient(connecthttp.NewTransport(ts.Client(), ts.URL)))

	_, req := verifyEmailRequest("019a0000-0000-7000-8000-000000000001", "AB12CD", "203.0.113.5")
	ctx := throughLoadBalancer(context.Background(), "203.0.113.5")
	ctx = withHeader(ctx, "X-Forwarded-For", "192.0.2.1,203.0.113.5,198.51.100.1")
	_, err = client.VerifyEmail(ctx, req)
	require.NoError(t, err)
	ts.Close() // waits for the handler, so its entry is written

	var headers []map[string]any
	for line := range strings.Lines(logs.String()) {
		var entry struct {
			Msg     string         `json:"msg"`
			Headers map[string]any `json:"headers"`
		}
		require.NoError(t, json.Unmarshal([]byte(line), &entry))
		if entry.Msg == "access log" {
			headers = append(headers, entry.Headers)
		}
	}
	require.Len(t, headers, 1)
	assert.Equal(t, "203.0.113.5", headers[0]["x_client_address"])
}

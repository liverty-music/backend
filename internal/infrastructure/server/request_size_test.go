package server_test

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	artistv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/artist/v1/artistv1connect"
	pushsubscriptionv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/push_subscription/v1/push_subscriptionv1connect"
	userv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/user/v1/userv1connect"
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	artistv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/artist/v1"
	pushv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/push_subscription/v1"
	userv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/user/v1"
	"connectrpc.com/connect/v2"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/liverty-music/backend/internal/adapter/rpc"
	rpcmocks "github.com/liverty-music/backend/internal/adapter/rpc/mocks"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/auth"
	authmocks "github.com/liverty-music/backend/internal/infrastructure/auth/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/server"
	usecasemocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/liverty-music/backend/pkg/authctx"
)

// sizeTestServer is the fan API's Connect server with its request limit, over
// mocked usecases: a call that reaches one without an expectation fails the
// test.
type sizeTestServer struct {
	url     string
	artists *usecasemocks.MockArtistUseCase
	pushes  *usecasemocks.MockPushSubscriptionUseCase
	users   *usecasemocks.MockUserUseCase
	fresh   *rpcmocks.MockFreshSignInVerifier
}

func newSizeTestServer(t *testing.T) *sizeTestServer {
	t.Helper()
	logger, err := logging.New(logging.WithWriter(io.Discard))
	require.NoError(t, err)
	validator := authmocks.NewMockTokenValidator(t)
	validator.EXPECT().ValidateToken(mock.Anything, "token").Return(&authctx.Claims{Sub: "sub-1"}, nil).Maybe()

	s := &sizeTestServer{
		artists: usecasemocks.NewMockArtistUseCase(t),
		pushes:  usecasemocks.NewMockPushSubscriptionUseCase(t),
		users:   usecasemocks.NewMockUserUseCase(t),
		fresh:   rpcmocks.NewMockFreshSignInVerifier(t),
	}
	cfg := testServerSettings("https://fan.example.com")
	cfg.MaxRequestBytes = 256 * 1024
	srv := server.NewConnectServer(cfg, logger, auth.NewAuthFunc(validator, nil), newTestRateLimiter(t), unusedHealthHandler, nil, nil,
		func(c *connect.Server) {
			artistv1connect.RegisterArtistServiceHandler(c, rpc.NewArtistHandler(s.artists, nil, logger))
		},
		func(c *connect.Server) {
			pushsubscriptionv1connect.RegisterPushSubscriptionServiceHandler(c, rpc.NewPushSubscriptionHandler(s.pushes, s.users, logger))
		},
		func(c *connect.Server) {
			userv1connect.RegisterUserServiceHandler(c, rpc.NewUserHandler(s.users, s.fresh, logger))
		},
	)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	s.url = ts.URL
	return s
}

// post sends a unary call with the message in binary protobuf, gzipped when
// asked, and returns the status and the body of the answer.
func (s *sizeTestServer) post(t *testing.T, procedure string, msg proto.Message, compress bool) (int, string) {
	t.Helper()
	body, err := proto.Marshal(msg)
	require.NoError(t, err)
	if compress {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		_, err := w.Write(body)
		require.NoError(t, err)
		require.NoError(t, w.Close())
		require.Less(t, buf.Len(), 10*1024)
		body = buf.Bytes()
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.url+procedure, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/proto")
	req.Header.Set("Authorization", "Bearer token")
	if compress {
		req.Header.Set("Content-Encoding", "gzip")
	}
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	answer, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return res.StatusCode, string(answer)
}

// pushCreate registers a browser with a push address of n characters.
func pushCreate(n int) *pushv1.CreateRequest {
	const prefix = "https://fcm.googleapis.com/fcm/send/"
	return &pushv1.CreateRequest{
		Endpoint: &entityv1.PushEndpoint{Value: prefix + strings.Repeat("a", n-len(prefix))},
		Keys:     &entityv1.PushKeys{P256Dh: "p256dh", Auth: "auth"},
	}
}

func TestConnectServer_RequestSize(t *testing.T) {
	t.Parallel()

	// @spec components/infrastructure/fan/api/server/request-size "Request too large"
	// @spec components/infrastructure/fan/api/server/request-size "Compressed request that grows too large"
	for name, compressed := range map[string]bool{"plain": false, "compressed": true} {
		t.Run("refuses 300 KiB, "+name, func(t *testing.T) {
			t.Parallel()
			s := newSizeTestServer(t)

			status, body := s.post(t, artistv1connect.ArtistServiceSearchProcedure,
				&artistv1.SearchRequest{Query: strings.Repeat("a", 300*1024)}, compressed)

			assert.Equal(t, http.StatusTooManyRequests, status)
			assert.Contains(t, body, `"resource_exhausted"`)
		})
	}

	// @spec components/infrastructure/fan/api/server/request-size "Ordinary request"
	t.Run("serves a push address of 2048 characters", func(t *testing.T) {
		t.Parallel()
		s := newSizeTestServer(t)
		req := pushCreate(2048)
		s.users.EXPECT().ResolveCaller(mock.Anything, "sub-1").Return(&entity.User{ID: "user-1"}, nil).Once()
		s.pushes.EXPECT().Create(mock.Anything, "user-1", req.Endpoint.Value, "p256dh", "auth").
			Return(&entity.PushSubscription{ID: "ps-1", UserID: "user-1", Endpoint: req.Endpoint.Value}, nil).Once()

		status, body := s.post(t, pushsubscriptionv1connect.PushSubscriptionServiceCreateProcedure, req, false)

		assert.Equal(t, http.StatusOK, status, body)
	})

	// @spec components/infrastructure/fan/api/server/request-size "Another text too long"
	t.Run("refuses a push address of 2049 characters", func(t *testing.T) {
		t.Parallel()
		s := newSizeTestServer(t)

		status, body := s.post(t, pushsubscriptionv1connect.PushSubscriptionServiceCreateProcedure, pushCreate(2049), false)

		assert.Equal(t, http.StatusBadRequest, status)
		assert.Contains(t, body, `"invalid_argument"`)
	})

	// @spec components/infrastructure/fan/api/server/request-size "Search query too long"
	t.Run("refuses a name search of 101 characters", func(t *testing.T) {
		t.Parallel()
		s := newSizeTestServer(t)

		status, body := s.post(t, artistv1connect.ArtistServiceSearchProcedure,
			&artistv1.SearchRequest{Query: strings.Repeat("あ", 101)}, false)

		assert.Equal(t, http.StatusBadRequest, status)
		assert.Contains(t, body, `"invalid_argument"`)
	})

	// @spec components/infrastructure/fan/api/server/request-size "Longest search query"
	t.Run("answers a name search of 100 characters", func(t *testing.T) {
		t.Parallel()
		s := newSizeTestServer(t)
		query := strings.Repeat("あ", 100)
		s.artists.EXPECT().Search(mock.Anything, query).Return(nil, nil).Once()

		status, body := s.post(t, artistv1connect.ArtistServiceSearchProcedure,
			&artistv1.SearchRequest{Query: query}, false)

		assert.Equal(t, http.StatusOK, status, body)
	})

	// @spec components/infrastructure/fan/api/server/request-size "ID token of a fan with a long email"
	t.Run("an ID token of 2400 characters reaches the usecase", func(t *testing.T) {
		t.Parallel()
		s := newSizeTestServer(t)
		idToken := strings.Repeat("t", 2400)
		s.users.EXPECT().ResolveCaller(mock.Anything, "sub-1").Return(&entity.User{ID: "user-1"}, nil).Once()
		s.fresh.EXPECT().VerifyFreshSignIn(mock.Anything, idToken, "sub-1").Return(nil).Once()
		s.users.EXPECT().Delete(mock.Anything, "user-1").Return(nil).Once()

		status, body := s.post(t, userv1connect.UserServiceDeleteProcedure, &userv1.DeleteRequest{IdToken: idToken}, false)

		assert.Equal(t, http.StatusOK, status, body)
	})
}

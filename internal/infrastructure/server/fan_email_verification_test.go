package server_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	emailverificationv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/email_verification/v1/email_verificationv1connect"
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	emailverificationv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/email_verification/v1"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/adapter/rpc"
	rpcmocks "github.com/liverty-music/backend/internal/adapter/rpc/mocks"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/auth"
	authmocks "github.com/liverty-music/backend/internal/infrastructure/auth/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/server"
	usecasemocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/liverty-music/backend/pkg/authctx"
)

const verificationFanToken = "fan-token"

type emailVerificationServer struct {
	client        emailverificationv1connect.EmailVerificationServiceClient
	users         *usecasemocks.MockUserUseCase
	verifications *usecasemocks.MockEmailVerificationUseCase
	freshSignIn   *rpcmocks.MockFreshSignInVerifier
}

// newEmailVerificationServer builds the fan Connect server the way
// di.InitializeApp does for EmailVerificationService: the AuthFunc with
// FanPublicProcedures and the server's validation interceptor. The signed-in
// identity identity-1 has the User user-1, unless a test says otherwise.
func newEmailVerificationServer(t *testing.T) *emailVerificationServer {
	t.Helper()
	logger, err := logging.New()
	require.NoError(t, err)
	validator := authmocks.NewMockTokenValidator(t)
	validator.EXPECT().ValidateToken(mock.Anything, verificationFanToken).
		Return(&authctx.Claims{Sub: "identity-1"}, nil).Maybe()

	s := &emailVerificationServer{
		users:         usecasemocks.NewMockUserUseCase(t),
		verifications: usecasemocks.NewMockEmailVerificationUseCase(t),
		freshSignIn:   rpcmocks.NewMockFreshSignInVerifier(t),
	}
	handlers := []server.RPCHandlerFunc{
		func(srv *connect.Server) {
			emailverificationv1connect.RegisterEmailVerificationServiceHandler(srv,
				rpc.NewEmailVerificationHandler(s.users, s.verifications, s.freshSignIn))
		},
	}
	authFunc := auth.NewAuthFunc(validator, auth.FanPublicProcedures())
	srv := server.NewConnectServer(testServerSettings(fanOrigin), logger, authFunc, newTestRateLimiter(t), unusedHealthHandler, nil, nil, handlers...)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	s.client = emailverificationv1connect.NewEmailVerificationServiceClient(connect.NewClient(connecthttp.NewTransport(ts.Client(), ts.URL)))
	return s
}

func (s *emailVerificationServer) signedInFan() {
	s.users.EXPECT().ResolveCaller(mock.Anything, "identity-1").
		Return(&entity.User{ID: "user-1", ProviderUserID: "identity-1", Email: "fan@example.com"}, nil)
}

func codeRequest(code string) *emailverificationv1.ConfirmRequest {
	return &emailverificationv1.ConfirmRequest{Code: &entityv1.EmailVerification_Code{Value: code}}
}

func TestFanServer_EmailVerification(t *testing.T) {
	t.Parallel()
	// A client context per call: connect writes into it, so parallel subtests
	// must not share one.
	signedIn := func() context.Context { return withBearer(context.Background(), verificationFanToken) }
	createTime := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)
	stored := &entity.EmailVerification{ID: "ev-1", UserID: "user-1", Email: "fan@example.com", Attempts: 2, CreateTime: createTime}
	newAddress := func(address, idToken string) *emailverificationv1.CreateRequest {
		req := &emailverificationv1.CreateRequest{Email: &entityv1.Email{Value: address}}
		if idToken != "" {
			req.IdToken = new(idToken)
		}
		return req
	}

	// @spec components/adapter/fan/api/rpc/email-verification "Not signed in"
	// @spec components/adapter/fan/api/rpc/user "Email verification without sign-in"
	t.Run("refuses a caller without a sign-in token", func(t *testing.T) {
		t.Parallel()
		s := newEmailVerificationServer(t)

		_, err := s.client.Confirm(context.Background(), codeRequest("012345"))

		assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
	})

	// @spec components/adapter/fan/api/rpc/email-verification "Caller has no account"
	t.Run("answers NotFound to an identity without a User", func(t *testing.T) {
		t.Parallel()
		s := newEmailVerificationServer(t)
		s.users.EXPECT().ResolveCaller(mock.Anything, "identity-1").Return(nil, apperr.New(codes.NotFound, "no user"))

		_, err := s.client.Get(signedIn(), &emailverificationv1.GetRequest{})

		assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err))
	})

	// @spec components/adapter/fan/api/rpc/email-verification "Own email"
	// @spec components/adapter/fan/api/rpc/email-verification "Code just sent"
	t.Run("creates for the caller's own email without a proof", func(t *testing.T) {
		t.Parallel()
		s := newEmailVerificationServer(t)
		s.signedInFan()
		s.verifications.EXPECT().Create(mock.Anything, "user-1", (*string)(nil)).Return(stored, nil)

		resp, err := s.client.Create(signedIn(), &emailverificationv1.CreateRequest{})

		require.NoError(t, err)
		assert.Equal(t, "fan@example.com", resp.GetEmailVerification().GetEmail().GetValue())
		assert.Equal(t, createTime, resp.GetEmailVerification().GetCreateTime().AsTime())
	})

	// @spec components/adapter/fan/api/rpc/email-verification "New address with a fresh sign-in"
	t.Run("creates for a new address with a fresh sign-in", func(t *testing.T) {
		t.Parallel()
		s := newEmailVerificationServer(t)
		s.signedInFan()
		s.freshSignIn.EXPECT().VerifyFreshSignIn(mock.Anything, "id-token", "identity-1").Return(nil)
		s.verifications.EXPECT().Create(mock.Anything, "user-1", new("new@example.com")).Return(stored, nil)

		_, err := s.client.Create(signedIn(), newAddress("new@example.com", "id-token"))

		assert.NoError(t, err)
	})

	// @spec components/adapter/fan/api/rpc/email-verification "Old sign-in"
	t.Run("refuses a new address after an old sign-in", func(t *testing.T) {
		t.Parallel()
		s := newEmailVerificationServer(t)
		s.signedInFan()
		s.freshSignIn.EXPECT().VerifyFreshSignIn(mock.Anything, "id-token", "identity-1").
			Return(apperr.New(codes.PermissionDenied, "the sign-in is too old"))

		_, err := s.client.Create(signedIn(), newAddress("new@example.com", "id-token"))

		assert.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err), "nothing is sent")
	})

	// The strict mocks fail the test when a usecase runs.
	for name, req := range map[string]*emailverificationv1.CreateRequest{
		// @spec components/adapter/fan/api/rpc/email-verification "No proof"
		"no proof": newAddress("new@example.com", ""),
		// @spec components/adapter/fan/api/rpc/email-verification "Malformed address"
		"malformed address": newAddress("not-an-address", "id-token"),
		"address too long":  newAddress(strings.Repeat("a", 154)+"@example.com", "id-token"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newEmailVerificationServer(t)

			_, err := s.client.Create(signedIn(), req)

			assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
		})
	}

	// @spec components/adapter/fan/api/rpc/email-verification "Nothing in progress"
	t.Run("answers NotFound when nothing is in progress", func(t *testing.T) {
		t.Parallel()
		s := newEmailVerificationServer(t)
		s.signedInFan()
		s.verifications.EXPECT().Get(mock.Anything, "user-1").Return(nil, apperr.New(codes.NotFound, "none"))

		_, err := s.client.Get(signedIn(), &emailverificationv1.GetRequest{})

		assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err))
	})

	// @spec components/adapter/fan/api/rpc/email-verification "Right code"
	t.Run("returns the User with a verified email", func(t *testing.T) {
		t.Parallel()
		s := newEmailVerificationServer(t)
		s.signedInFan()
		s.verifications.EXPECT().Confirm(mock.Anything, "user-1", "012345").
			Return(&entity.User{ID: "user-1", ProviderUserID: "identity-1", Email: "fan@example.com", EmailVerified: true}, nil)

		resp, err := s.client.Confirm(signedIn(), codeRequest("012345"))

		require.NoError(t, err)
		assert.True(t, resp.GetUser().GetEmailVerified())
		assert.Equal(t, "fan@example.com", resp.GetUser().GetEmail().GetValue())
	})

	// @spec components/adapter/fan/api/rpc/email-verification "Five digits"
	t.Run("refuses five digits without counting an attempt", func(t *testing.T) {
		t.Parallel()
		s := newEmailVerificationServer(t)

		_, err := s.client.Confirm(signedIn(), codeRequest("12345"))

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	})
}

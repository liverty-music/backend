package rpc_test

import (
	"context"
	"testing"

	userv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/user/v1/userv1connect"
	entitypb "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	userv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/user/v1"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/adapter/rpc"
	rpcmocks "github.com/liverty-music/backend/internal/adapter/rpc/mocks"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/liverty-music/backend/pkg/authctx"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

const (
	testCallerUserID = "user-1"
	testCallerExtID  = "ext-123"
)

// The caller's User is resolved by UserUseCase.ResolveCaller (see
// internal/usecase/user_uc.go); these tests exercise the handler's
// proto<->entity mapping, the checks it runs before the usecase, and error
// propagation.

func newUserHandler(t *testing.T) (*rpc.UserHandler, *mocks.MockUserUseCase) {
	t.Helper()
	h, userUC, _ := newUserHandlerWithFreshSignIn(t)
	return h, userUC
}

// newUserHandlerWithFreshSignIn also returns the mocked fresh-sign-in check,
// which fails the test when called without an expectation.
func newUserHandlerWithFreshSignIn(t *testing.T) (*rpc.UserHandler, *mocks.MockUserUseCase, *rpcmocks.MockFreshSignInVerifier) {
	t.Helper()
	logger, err := logging.New()
	require.NoError(t, err)
	userUC := mocks.NewMockUserUseCase(t)
	freshSignIn := rpcmocks.NewMockFreshSignInVerifier(t)
	return rpc.NewUserHandler(userUC, freshSignIn, logger), userUC, freshSignIn
}

// newUserBoundaryClient serves the fan UserService behind the consumer
// server's authn middleware and validation interceptor.
func newUserBoundaryClient(t *testing.T, h *rpc.UserHandler) userv1connect.UserServiceClient {
	t.Helper()
	srv := newFanBoundaryServer(t, func(s *connect.Server) {
		userv1connect.RegisterUserServiceHandler(s, h)
	})
	return userv1connect.NewUserServiceClient(connect.NewClient(connecthttp.NewTransport(srv.Client(), srv.URL)))
}

func callerUser() *entity.User {
	return &entity.User{ID: testCallerUserID, ProviderUserID: testCallerExtID, Email: "test@example.com"}
}

func TestUserHandler_NotSignedIn(t *testing.T) {
	t.Parallel()

	// @spec components/adapter/fan/api/rpc/user "Not signed in"
	t.Run("every call other than RequestPasskeyRecovery fails with UNAUTHENTICATED without a sign-in token", func(t *testing.T) {
		t.Parallel()
		// The mock fails the test if any usecase method runs.
		h, _ := newUserHandler(t)
		client := newUserBoundaryClient(t, h)
		ctx := context.Background()

		_, getErr := client.Get(ctx, &userv1.GetRequest{})
		_, createErr := client.Create(ctx, &userv1.CreateRequest{Email: &entitypb.Email{Value: "a@example.com"}})
		_, updateErr := client.Update(ctx, &userv1.UpdateRequest{PhoneNumber: &entitypb.PhoneNumber{Value: "+819098765432"}})
		_, langErr := client.SetPreferredLanguage(ctx, &userv1.SetPreferredLanguageRequest{PreferredLanguage: "en"})
		_, homeErr := client.SetHome(ctx, &userv1.SetHomeRequest{Home: &entitypb.Home{CountryCode: "JP", Level_1: "JP-13"}})
		_, resendErr := client.ResendEmailVerification(ctx, &userv1.ResendEmailVerificationRequest{})
		// @spec components/adapter/fan/api/rpc/user "Not signed in"
		_, nameErr := client.SetDisplayName(ctx, &userv1.SetDisplayNameRequest{DisplayName: &entitypb.DisplayName{Value: "りん"}})
		_, blockersErr := client.ListDeletionBlockers(ctx, &userv1.ListDeletionBlockersRequest{})
		_, deleteErr := client.Delete(ctx, &userv1.DeleteRequest{IdToken: "id-token"})

		for _, err := range []error{getErr, createErr, updateErr, langErr, homeErr, resendErr, blockersErr, deleteErr, nameErr} {
			assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
		}
	})
}

func TestUserHandler_SetDisplayName(t *testing.T) {
	t.Parallel()

	signedIn := func() context.Context {
		return authctx.WithClaims(context.Background(), &authctx.Claims{Sub: testCallerExtID})
	}

	for _, tt := range []struct {
		name string
		req  *userv1.SetDisplayNameRequest
		want *string
	}{
		// @spec components/adapter/fan/api/rpc/user "Fan chooses a display name"
		{"set the display name", &userv1.SetDisplayNameRequest{DisplayName: &entitypb.DisplayName{Value: "りん"}}, new("りん")},
		// @spec components/adapter/fan/api/rpc/user "Fan removes it"
		{"remove it without one in the request", &userv1.SetDisplayNameRequest{}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, userUC := newUserHandler(t)
			userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).Return(callerUser(), nil).Once()
			updated := callerUser()
			updated.DisplayName = tt.want
			userUC.EXPECT().SetDisplayName(mock.Anything, testCallerUserID, tt.want).Return(updated, nil).Once()

			resp, err := h.SetDisplayName(signedIn(), tt.req)

			require.NoError(t, err)
			assert.Equal(t, tt.want != nil, resp.GetUser().HasDisplayName())
			assert.Equal(t, tt.want, pb.ToDisplayName(resp.GetUser().GetDisplayName()))
		})
	}

	// @spec components/adapter/fan/api/rpc/user "Malformed display name"
	t.Run("reject a malformed one before the caller is resolved", func(t *testing.T) {
		t.Parallel()
		// The mock fails the test if any usecase method runs.
		h, _ := newUserHandler(t)

		_, err := h.SetDisplayName(signedIn(), &userv1.SetDisplayNameRequest{
			DisplayName: &entitypb.DisplayName{Value: "123456789012345678901"},
		})

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})
}

func TestUserHandler_RequestPasskeyRecovery(t *testing.T) {
	t.Parallel()

	recoveryRequest := func(email string) *userv1.RequestPasskeyRecoveryRequest {
		return &userv1.RequestPasskeyRecoveryRequest{Email: &entitypb.Email{Value: email}}
	}

	// @spec components/adapter/fan/api/rpc/user "Recovery request without sign-in"
	// @spec components/adapter/fan/api/rpc/user "Well-formed address"
	t.Run("is handled without a sign-in token and answers an empty success after running the usecase", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		userUC.EXPECT().RequestPasskeyRecovery(mock.Anything, "fan@example.com").Return().Once()
		client := newUserBoundaryClient(t, h)

		resp, err := client.RequestPasskeyRecovery(context.Background(), recoveryRequest("fan@example.com"))

		require.NoError(t, err)
		assert.True(t, proto.Equal(&userv1.RequestPasskeyRecoveryResponse{}, resp))
	})

	t.Run("uses no sign-in identity when the caller presents one", func(t *testing.T) {
		t.Parallel()
		// The strict mock fails the test if ResolveCaller or any other usecase
		// method runs.
		h, userUC := newUserHandler(t)
		userUC.EXPECT().RequestPasskeyRecovery(mock.Anything, "fan@example.com").Return().Once()
		client := newUserBoundaryClient(t, h)

		_, err := client.RequestPasskeyRecovery(withFanToken(recoveryRequest("fan@example.com")))

		require.NoError(t, err)
	})

	// @spec components/adapter/fan/api/rpc/user "Malformed address"
	t.Run("fails with InvalidArgument for a malformed or missing address and runs no usecase", func(t *testing.T) {
		t.Parallel()
		h, _ := newUserHandler(t)
		client := newUserBoundaryClient(t, h)

		_, malformedErr := client.RequestPasskeyRecovery(context.Background(), recoveryRequest("not-an-address"))
		_, missingErr := client.RequestPasskeyRecovery(context.Background(), &userv1.RequestPasskeyRecoveryRequest{})

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(malformedErr))
		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(missingErr))
	})
}

func TestUserHandler_Get(t *testing.T) {
	t.Parallel()

	// @spec components/adapter/fan/api/rpc/user "Own account"
	t.Run("proceed for the caller's User", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).Return(callerUser(), nil).Once()

		resp, err := h.Get(authedCtx(testCallerExtID), &userv1.GetRequest{})

		require.NoError(t, err)
		assert.Equal(t, testCallerUserID, resp.GetUser().GetId().GetValue())
	})

	// @spec components/adapter/fan/api/rpc/user "Email not verified"
	t.Run("say whether the User's email is verified", func(t *testing.T) {
		t.Parallel()
		for _, verified := range []bool{false, true} {
			h, userUC := newUserHandler(t)
			u := callerUser()
			u.EmailVerified = verified
			userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).Return(u, nil).Once()

			resp, err := h.Get(authedCtx(testCallerExtID), &userv1.GetRequest{})

			require.NoError(t, err)
			assert.Equal(t, verified, resp.GetUser().GetEmailVerified())
		}
	})

	// @spec components/adapter/fan/api/rpc/user "Caller reads their profile"
	t.Run("return the caller's home and preferred language", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		u := callerUser()
		u.PreferredLanguage = "ja"
		u.Home = &entity.Home{CountryCode: "JP", Level1: "JP-13"}
		userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).Return(u, nil).Once()

		resp, err := h.Get(authedCtx(testCallerExtID), &userv1.GetRequest{})

		require.NoError(t, err)
		assert.Equal(t, "test@example.com", resp.GetUser().GetEmail().GetValue())
		assert.Equal(t, "ja", resp.GetUser().GetPreferredLanguage())
		assert.Equal(t, "JP-13", resp.GetUser().GetHome().GetLevel_1())
	})

	// @spec components/adapter/fan/api/rpc/user "Missing user id"
	t.Run("act on the caller's own User though the request carries no User id", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).Return(callerUser(), nil).Once()
		client := newUserBoundaryClient(t, h)

		resp, err := client.Get(withFanToken(&userv1.GetRequest{}))

		require.NoError(t, err)
		assert.Equal(t, testCallerUserID, resp.GetUser().GetId().GetValue())
	})

	// @spec components/adapter/fan/api/rpc/user "Another user's account"
	t.Run("resolve only the caller's identity", func(t *testing.T) {
		t.Parallel()
		// No request names a User: the generated requests have no user id
		// field, and the handler hands only the caller's identity to the
		// usecase, so another User's account can never be named.
		h, userUC := newUserHandler(t)
		userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).Return(callerUser(), nil).Once()

		resp, err := h.Get(authedCtx(testCallerExtID), &userv1.GetRequest{})

		require.NoError(t, err)
		assert.Equal(t, testCallerUserID, resp.GetUser().GetId().GetValue())
		assert.Nil(t, (&userv1.GetRequest{}).ProtoReflect().Descriptor().Fields().ByName("user_id"), "GetRequest names no User")
		assert.Nil(t, (&userv1.SetHomeRequest{}).ProtoReflect().Descriptor().Fields().ByName("user_id"), "SetHomeRequest names no User")
		assert.Nil(t, (&userv1.SetPreferredLanguageRequest{}).ProtoReflect().Descriptor().Fields().ByName("user_id"), "SetPreferredLanguageRequest names no User")
		assert.Nil(t, (&userv1.UpdateRequest{}).ProtoReflect().Descriptor().Fields().ByName("user_id"), "UpdateRequest names no User")
		assert.Nil(t, (&userv1.ResendEmailVerificationRequest{}).ProtoReflect().Descriptor().Fields().ByName("user_id"), "ResendEmailVerificationRequest names no User")
	})

	// @spec components/adapter/fan/api/rpc/user "Caller has no account"
	t.Run("return NOT_FOUND when the caller has no User", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		userUC.EXPECT().ResolveCaller(mock.Anything, "ext-unknown").
			Return(nil, apperr.New(apperr.ErrNotFound.Code, "user not found")).Once()

		resp, err := h.Get(authedCtx("ext-unknown"), &userv1.GetRequest{})

		assert.Nil(t, resp)
		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func TestUserHandler_Create(t *testing.T) {
	t.Parallel()

	identityCtx := func() context.Context {
		return authctx.WithClaims(context.Background(), &authctx.Claims{Sub: testCallerExtID, Email: "id@example.com"})
	}

	// @spec components/adapter/fan/api/rpc/user "First sign-in"
	t.Run("register the sign-in identity with the preferred language", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		userUC.EXPECT().Create(mock.Anything, mock.MatchedBy(func(nu *entity.NewUser) bool {
			return nu.ProviderUserID == testCallerExtID && nu.Email == "id@example.com" && nu.DisplayName == nil && nu.PreferredLanguage == "ja"
		})).Return(&entity.User{ID: testCallerUserID, ProviderUserID: testCallerExtID, Email: "id@example.com", PreferredLanguage: "ja"}, nil).Once()

		resp, err := h.Create(identityCtx(), &userv1.CreateRequest{
			Email:             &entitypb.Email{Value: "id@example.com"},
			PreferredLanguage: "ja",
		})

		require.NoError(t, err)
		assert.Equal(t, "id@example.com", resp.GetUser().GetEmail().GetValue())
		assert.Equal(t, "ja", resp.GetUser().GetPreferredLanguage())
	})

	for _, tt := range []struct {
		name     string
		verified bool
	}{
		// @spec components/adapter/fan/api/rpc/user "Token says verified"
		{name: "tell the usecase the email is verified when the token says so", verified: true},
		// @spec components/adapter/fan/api/rpc/user "Token does not say"
		{name: "tell the usecase the email is not verified when the token does not say", verified: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, userUC := newUserHandler(t)
			userUC.EXPECT().Create(mock.Anything, mock.MatchedBy(func(nu *entity.NewUser) bool {
				return nu.EmailVerified == tt.verified
			})).Return(&entity.User{ID: testCallerUserID, Email: "id@example.com", EmailVerified: tt.verified}, nil).Once()
			ctx := authctx.WithClaims(context.Background(), &authctx.Claims{Sub: testCallerExtID, Email: "id@example.com", EmailVerified: tt.verified})

			resp, err := h.Create(ctx, &userv1.CreateRequest{
				Email:             &entitypb.Email{Value: "id@example.com"},
				PreferredLanguage: "ja",
			})

			require.NoError(t, err)
			assert.Equal(t, tt.verified, resp.GetUser().GetEmailVerified())
		})
	}

	// @spec components/adapter/fan/api/rpc/user "Guest had chosen one"
	t.Run("take the display name from the request", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		userUC.EXPECT().Create(mock.Anything, mock.MatchedBy(func(nu *entity.NewUser) bool {
			return nu.DisplayName != nil && *nu.DisplayName == "りん"
		})).Return(&entity.User{ID: testCallerUserID, Email: "id@example.com", DisplayName: new("りん")}, nil).Once()

		resp, err := h.Create(identityCtx(), &userv1.CreateRequest{
			Email:             &entitypb.Email{Value: "id@example.com"},
			PreferredLanguage: "ja",
			DisplayName:       &entitypb.DisplayName{Value: "りん"},
		})

		require.NoError(t, err)
		assert.Equal(t, "りん", resp.GetUser().GetDisplayName().GetValue())
	})

	// The claims carry no name at all, so whatever the identity is called, a
	// request without a display name makes a User without one.
	// @spec components/adapter/fan/api/rpc/user "Sign-in identity that carries a name"
	t.Run("take no name from the sign-in identity", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		userUC.EXPECT().Create(mock.Anything, mock.MatchedBy(func(nu *entity.NewUser) bool {
			return nu.DisplayName == nil
		})).Return(&entity.User{ID: testCallerUserID, Email: "id@example.com"}, nil).Once()

		resp, err := h.Create(identityCtx(), &userv1.CreateRequest{
			Email:             &entitypb.Email{Value: "id@example.com"},
			PreferredLanguage: "ja",
		})

		require.NoError(t, err)
		assert.False(t, resp.GetUser().HasDisplayName())
	})

	// @spec components/adapter/fan/api/rpc/user "Request email differs from the identity"
	t.Run("take the email from the sign-in identity, not the request", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		userUC.EXPECT().Create(mock.Anything, mock.MatchedBy(func(nu *entity.NewUser) bool {
			return nu.Email == "id@example.com"
		})).Return(&entity.User{ID: testCallerUserID, Email: "id@example.com"}, nil).Once()

		resp, err := h.Create(identityCtx(), &userv1.CreateRequest{
			Email:             &entitypb.Email{Value: "other@example.com"},
			PreferredLanguage: "ja",
		})

		require.NoError(t, err)
		assert.Equal(t, "id@example.com", resp.GetUser().GetEmail().GetValue())
	})

	// @spec components/adapter/fan/api/rpc/user "Returning identity"
	t.Run("return the existing User the usecase returns", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		existing := callerUser()
		userUC.EXPECT().Create(mock.Anything, mock.Anything).Return(existing, nil).Once()

		resp, err := h.Create(identityCtx(), &userv1.CreateRequest{
			Email:             &entitypb.Email{Value: "id@example.com"},
			PreferredLanguage: "ja",
		})

		require.NoError(t, err)
		assert.Equal(t, testCallerUserID, resp.GetUser().GetId().GetValue())
	})

	// @spec components/adapter/fan/api/rpc/user "Missing email in the request"
	t.Run("return INVALID_ARGUMENT without an email", func(t *testing.T) {
		t.Parallel()
		h, _ := newUserHandler(t)
		client := newUserBoundaryClient(t, h)

		_, err := client.Create(withFanToken(&userv1.CreateRequest{PreferredLanguage: "ja"}))

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	})

	// @spec components/adapter/fan/api/rpc/user "Missing preferred language"
	t.Run("return INVALID_ARGUMENT without a preferred language", func(t *testing.T) {
		t.Parallel()
		// The mock fails the test if a User is created.
		h, _ := newUserHandler(t)
		client := newUserBoundaryClient(t, h)

		_, err := client.Create(withFanToken(&userv1.CreateRequest{Email: &entitypb.Email{Value: "id@example.com"}}))

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	})

	t.Run("reject a request without a preferred language at the handler too", func(t *testing.T) {
		t.Parallel()
		h, _ := newUserHandler(t)

		_, err := h.Create(identityCtx(), &userv1.CreateRequest{Email: &entitypb.Email{Value: "id@example.com"}})

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	})
}

func TestUserHandler_Update(t *testing.T) {
	t.Parallel()

	// @spec components/adapter/fan/api/rpc/user "Fan corrects their phone number"
	t.Run("change only the phone number", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		updated := callerUser()
		updated.FullName = new("山田 花子")
		updated.PhoneNumber = new("+819098765432")
		userUC.EXPECT().Update(mock.Anything, testCallerExtID,
			mock.MatchedBy(func(fullName *string) bool { return fullName == nil }),
			mock.MatchedBy(func(phone *string) bool { return phone != nil && *phone == "+819098765432" })).
			Return(updated, nil).Once()

		resp, err := h.Update(authedCtx(testCallerExtID), &userv1.UpdateRequest{
			PhoneNumber: &entitypb.PhoneNumber{Value: "+819098765432"},
		})

		require.NoError(t, err)
		assert.Equal(t, "+819098765432", resp.GetUser().GetPhoneNumber().GetValue())
		assert.Equal(t, "山田 花子", resp.GetUser().GetFullName().GetValue(), "the full name is unchanged")
	})

	// @spec components/adapter/fan/api/rpc/user "Nothing to update"
	t.Run("return INVALID_ARGUMENT with neither a full name nor a phone number", func(t *testing.T) {
		t.Parallel()
		// The mock fails the test if the usecase runs.
		h, _ := newUserHandler(t)

		_, direct := h.Update(authedCtx(testCallerExtID), &userv1.UpdateRequest{})
		_, viaBoundary := newUserBoundaryClient(t, h).Update(withFanToken(&userv1.UpdateRequest{}))

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(direct))
		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(viaBoundary))
	})

	// @spec components/adapter/fan/api/rpc/user "Domestic-format phone number on update"
	t.Run("return INVALID_ARGUMENT for a domestic-format phone number", func(t *testing.T) {
		t.Parallel()
		h, _ := newUserHandler(t)
		req := &userv1.UpdateRequest{PhoneNumber: &entitypb.PhoneNumber{Value: "090-9876-5432"}}

		_, direct := h.Update(authedCtx(testCallerExtID), req)
		_, viaBoundary := newUserBoundaryClient(t, h).Update(withFanToken(req))

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(direct))
		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(viaBoundary))
	})

	t.Run("return INVALID_ARGUMENT for an empty full name", func(t *testing.T) {
		t.Parallel()
		h, _ := newUserHandler(t)

		_, err := h.Update(authedCtx(testCallerExtID), &userv1.UpdateRequest{
			FullName: &entitypb.FullName{Value: ""},
		})

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	})

	t.Run("return the usecase failure unchanged", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		userUC.EXPECT().Update(mock.Anything, testCallerExtID, mock.Anything, mock.Anything).
			Return(nil, apperr.New(apperr.ErrNotFound.Code, "user not found")).Once()

		_, err := h.Update(authedCtx(testCallerExtID), &userv1.UpdateRequest{
			FullName: &entitypb.FullName{Value: "山田 花子"},
		})

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func TestUserHandler_SetHome(t *testing.T) {
	t.Parallel()

	homeProto := &entitypb.Home{CountryCode: "JP", Level_1: "JP-13"}

	// @spec components/adapter/fan/api/rpc/user "Home set"
	t.Run("return the User with the new home", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		updated := callerUser()
		updated.Home = &entity.Home{CountryCode: "JP", Level1: "JP-13"}
		userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).Return(callerUser(), nil).Once()
		userUC.EXPECT().SetHome(mock.Anything, testCallerUserID,
			mock.MatchedBy(func(home *entity.Home) bool { return home.CountryCode == "JP" && home.Level1 == "JP-13" })).
			Return(updated, nil).Once()

		resp, err := h.SetHome(authedCtx(testCallerExtID), &userv1.SetHomeRequest{Home: homeProto})

		require.NoError(t, err)
		assert.Equal(t, "JP", resp.GetUser().GetHome().GetCountryCode())
		assert.Equal(t, "JP-13", resp.GetUser().GetHome().GetLevel_1())
	})

	// @spec components/adapter/fan/api/rpc/user "Missing home"
	t.Run("return INVALID_ARGUMENT without a home", func(t *testing.T) {
		t.Parallel()
		// The mock fails the test if the usecase runs.
		h, _ := newUserHandler(t)

		_, err := newUserBoundaryClient(t, h).SetHome(withFanToken(&userv1.SetHomeRequest{}))

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	})

	// @spec components/adapter/fan/api/rpc/user "Another user's account"
	t.Run("change only the caller's own home", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).Return(callerUser(), nil).Once()
		// UpdateHome runs for the resolved caller's id and no other.
		userUC.EXPECT().SetHome(mock.Anything, testCallerUserID, mock.Anything).Return(callerUser(), nil).Once()

		_, err := h.SetHome(authedCtx(testCallerExtID), &userv1.SetHomeRequest{Home: homeProto})

		require.NoError(t, err)
	})

	// @spec components/adapter/fan/api/rpc/user "Well-formed code that is no first-level Area"
	t.Run("return the usecase's INVALID_ARGUMENT for a code that is no first-level Area", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).Return(callerUser(), nil).Once()
		userUC.EXPECT().SetHome(mock.Anything, testCallerUserID, mock.Anything).
			Return(nil, apperr.New(apperr.ErrInvalidArgument.Code, "no first-level Area")).Once()

		_, err := h.SetHome(authedCtx(testCallerExtID), &userv1.SetHomeRequest{Home: &entitypb.Home{CountryCode: "JP", Level_1: "JP-99"}})

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	t.Run("accept a territory as the home", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).Return(callerUser(), nil).Once()
		userUC.EXPECT().SetHome(mock.Anything, testCallerUserID,
			mock.MatchedBy(func(home *entity.Home) bool { return home.Level1 == "HK" })).Return(callerUser(), nil).Once()

		_, err := newUserBoundaryClient(t, h).SetHome(withFanToken(&userv1.SetHomeRequest{Home: &entitypb.Home{CountryCode: "HK", Level_1: "HK"}}))

		require.NoError(t, err)
	})

	t.Run("return NOT_FOUND when the caller has no User", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).
			Return(nil, apperr.New(apperr.ErrNotFound.Code, "user not found")).Once()

		_, err := h.SetHome(authedCtx(testCallerExtID), &userv1.SetHomeRequest{Home: homeProto})

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func TestUserHandler_SetPreferredLanguage(t *testing.T) {
	t.Parallel()

	// @spec components/adapter/fan/api/rpc/user "Language changed"
	t.Run("return the User with the new language", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		updated := callerUser()
		updated.PreferredLanguage = "en"
		userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).Return(callerUser(), nil).Once()
		userUC.EXPECT().SetPreferredLanguage(mock.Anything, testCallerUserID, "en").Return(updated, nil).Once()

		resp, err := h.SetPreferredLanguage(authedCtx(testCallerExtID), &userv1.SetPreferredLanguageRequest{
			PreferredLanguage: "en",
		})

		require.NoError(t, err)
		assert.Equal(t, "en", resp.GetUser().GetPreferredLanguage())
	})

	// @spec components/adapter/fan/api/rpc/user "Malformed language from a caller without an account"
	t.Run("return INVALID_ARGUMENT before resolving the caller", func(t *testing.T) {
		t.Parallel()
		// The format check runs before ResolveCaller, so a caller without an
		// account sees InvalidArgument, not NotFound; the mock fails the test
		// if ResolveCaller runs.
		h, _ := newUserHandler(t)

		_, err := h.SetPreferredLanguage(authedCtx("ext-unknown"), &userv1.SetPreferredLanguageRequest{
			PreferredLanguage: "ja-JP",
		})

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	})

	t.Run("return INVALID_ARGUMENT for every malformed language", func(t *testing.T) {
		t.Parallel()
		for _, bad := range []string{"", "e", "eng", "EN", "42", "ja-JP", "english", " ja"} {
			t.Run(bad, func(t *testing.T) {
				t.Parallel()
				h, _ := newUserHandler(t)

				_, err := h.SetPreferredLanguage(authedCtx(testCallerExtID), &userv1.SetPreferredLanguageRequest{
					PreferredLanguage: bad,
				})

				assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
			})
		}
	})
}

func TestUserHandler_ResendEmailVerification(t *testing.T) {
	t.Parallel()

	// @spec components/adapter/fan/api/rpc/user "Caller resends their own email"
	t.Run("delegate to the usecase with the caller's identity", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		userUC.EXPECT().ResendEmailVerification(mock.Anything, testCallerExtID).Return(nil).Once()

		resp, err := h.ResendEmailVerification(authedCtx(testCallerExtID), &userv1.ResendEmailVerificationRequest{})

		require.NoError(t, err)
		assert.NotNil(t, resp)
	})

	// @spec components/adapter/fan/api/rpc/user "Usecase failure returned unchanged"
	t.Run("return the usecase failure unchanged", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name    string
			ucErr   error
			wantErr error
		}{
			{"ResourceExhausted on rate limit", apperr.New(apperr.ErrResourceExhausted.Code, "resend rate limit exceeded"), apperr.ErrResourceExhausted},
			{"Unavailable when the request cannot be announced", apperr.New(apperr.ErrUnavailable.Code, "announce email verification resend request"), apperr.ErrUnavailable},
			{"NotFound when the caller has no User", apperr.New(apperr.ErrNotFound.Code, "user not found"), apperr.ErrNotFound},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				h, userUC := newUserHandler(t)
				userUC.EXPECT().ResendEmailVerification(mock.Anything, testCallerExtID).Return(tc.ucErr).Once()

				resp, err := h.ResendEmailVerification(authedCtx(testCallerExtID), &userv1.ResendEmailVerificationRequest{})

				assert.Nil(t, resp)
				assert.ErrorIs(t, err, tc.wantErr)
			})
		}
	})
}

func TestUserHandler_ListDeletionBlockers(t *testing.T) {
	t.Parallel()

	// @spec components/adapter/fan/api/rpc/user "Caller holds an upcoming ticket"
	t.Run("return the caller's upcoming ticket blocker", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).Return(callerUser(), nil).Once()
		userUC.EXPECT().ListDeletionBlockers(mock.Anything, testCallerUserID).
			Return([]entity.DeletionBlocker{{Kind: entity.DeletionBlockerKindUpcomingTicket, Count: 1}}, nil).Once()

		resp, err := h.ListDeletionBlockers(authedCtx(testCallerExtID), &userv1.ListDeletionBlockersRequest{})

		require.NoError(t, err)
		require.Len(t, resp.GetBlockers(), 1)
		assert.Equal(t, entitypb.DeletionBlocker_KIND_UPCOMING_TICKET, resp.GetBlockers()[0].GetKind())
		assert.Equal(t, int32(1), resp.GetBlockers()[0].GetCount())
	})

	// @spec components/adapter/fan/api/rpc/user "Nothing in progress"
	t.Run("return no blocker when nothing is in progress", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).Return(callerUser(), nil).Once()
		userUC.EXPECT().ListDeletionBlockers(mock.Anything, testCallerUserID).Return([]entity.DeletionBlocker{}, nil).Once()

		resp, err := h.ListDeletionBlockers(authedCtx(testCallerExtID), &userv1.ListDeletionBlockersRequest{})

		require.NoError(t, err)
		assert.Empty(t, resp.GetBlockers())
	})

	t.Run("return NOT_FOUND when the caller has no User", func(t *testing.T) {
		t.Parallel()
		h, userUC := newUserHandler(t)
		userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).
			Return(nil, apperr.New(apperr.ErrNotFound.Code, "user not found")).Once()

		_, err := h.ListDeletionBlockers(authedCtx(testCallerExtID), &userv1.ListDeletionBlockersRequest{})

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func TestUserHandler_Delete(t *testing.T) {
	t.Parallel()
	const idToken = "id-token"

	// @spec components/adapter/fan/api/rpc/user "Deleting only oneself"
	// @spec components/adapter/fan/api/rpc/user "Fresh sign-in"
	t.Run("delete the caller's own User after checking the caller's fresh sign-in", func(t *testing.T) {
		t.Parallel()
		h, userUC, freshSignIn := newUserHandlerWithFreshSignIn(t)
		userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).Return(callerUser(), nil).Once()
		freshSignIn.EXPECT().VerifyFreshSignIn(mock.Anything, idToken, testCallerExtID).Return(nil).Once()
		userUC.EXPECT().Delete(mock.Anything, testCallerUserID).Return(nil).Once()

		_, err := h.Delete(authedCtx(testCallerExtID), &userv1.DeleteRequest{IdToken: idToken})

		require.NoError(t, err)
	})

	// @spec components/adapter/fan/api/rpc/user "Old sign-in"
	// @spec components/adapter/fan/api/rpc/user "Proof of another identity"
	t.Run("return PERMISSION_DENIED and delete nothing when the proof fails the check", func(t *testing.T) {
		t.Parallel()
		// The mock fails the test if UserUseCase.Delete runs.
		h, userUC, freshSignIn := newUserHandlerWithFreshSignIn(t)
		userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).Return(callerUser(), nil).Once()
		freshSignIn.EXPECT().VerifyFreshSignIn(mock.Anything, idToken, testCallerExtID).
			Return(apperr.New(apperr.ErrPermissionDenied.Code, "the sign-in is not fresh")).Once()

		_, err := h.Delete(authedCtx(testCallerExtID), &userv1.DeleteRequest{IdToken: idToken})

		assert.ErrorIs(t, err, apperr.ErrPermissionDenied)
	})

	// @spec components/adapter/fan/api/rpc/user "No proof"
	t.Run("return INVALID_ARGUMENT without a proof and run no usecase", func(t *testing.T) {
		t.Parallel()
		// The mocks fail the test if the check or a usecase runs.
		h, _, _ := newUserHandlerWithFreshSignIn(t)

		_, err := newUserBoundaryClient(t, h).Delete(withFanToken(&userv1.DeleteRequest{}))

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	})

	// @spec components/adapter/fan/api/rpc/user "Caller with an upcoming ticket"
	t.Run("return the usecase's FAILED_PRECONDITION for a caller with a blocker", func(t *testing.T) {
		t.Parallel()
		h, userUC, freshSignIn := newUserHandlerWithFreshSignIn(t)
		userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).Return(callerUser(), nil).Once()
		freshSignIn.EXPECT().VerifyFreshSignIn(mock.Anything, idToken, testCallerExtID).Return(nil).Once()
		userUC.EXPECT().Delete(mock.Anything, testCallerUserID).
			Return(apperr.New(apperr.ErrFailedPrecondition.Code, "user has activity in progress")).Once()

		_, err := h.Delete(authedCtx(testCallerExtID), &userv1.DeleteRequest{IdToken: idToken})

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
}

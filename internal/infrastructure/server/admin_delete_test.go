package server_test

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	adminartistv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/admin/artist/v1/artistv1connect"
	adminorganizerv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/admin/organizer/v1/organizerv1connect"
	adminuserv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/admin/user/v1/userv1connect"
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	adminorganizerv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/admin/organizer/v1"
	adminuserv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/admin/user/v1"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/liverty-music/backend/internal/adapter/rpc"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/auth"
	authmocks "github.com/liverty-music/backend/internal/infrastructure/auth/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/server"
	"github.com/liverty-music/backend/internal/infrastructure/server/ratelimit"
	usecasemocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/liverty-music/backend/pkg/authctx"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const (
	deleteAdminToken    = "delete-admin-token"
	deleteNonAdminToken = "delete-viewer-token"
	deleteOrganizerID   = "019a0000-0000-7000-8000-0000000000d1"
	deleteUserID        = "019a0000-0000-7000-8000-0000000000d2"
)

// newTestAdminDeleteServer builds the admin Connect server as provider.go does
// (no public procedures, server-wide admin-role interceptor, the server's own
// validation interceptor) with the admin OrganizerService and UserService
// mounted on the given usecase mocks, and the admin ArtistService on the
// OrganizerUseCase mock.
// newTestAdminDeleteServer serves the admin Organizer, User and Artist
// services; the Artist service runs on artistUC when one is given, else on a
// strict mock that fails the test when it is called.
func newTestAdminDeleteServer(t *testing.T, organizerUC *usecasemocks.MockOrganizerUseCase, userUC *usecasemocks.MockUserUseCase, artistUC ...*usecasemocks.MockArtistUseCase) *httptest.Server {
	artistUseCase := usecasemocks.NewMockArtistUseCase(t)
	if len(artistUC) > 0 {
		artistUseCase = artistUC[0]
	}
	t.Helper()
	logger, err := logging.New()
	require.NoError(t, err)

	validator := authmocks.NewMockTokenValidator(t)
	validator.EXPECT().ValidateToken(mock.Anything, deleteAdminToken).
		Return(&authctx.Claims{Sub: "admin-user", Roles: []string{"admin"}}, nil).Maybe()
	validator.EXPECT().ValidateToken(mock.Anything, deleteNonAdminToken).
		Return(&authctx.Claims{Sub: "regular-user", Roles: []string{"viewer"}}, nil).Maybe()

	rateLimiter := ratelimit.NewLimiter(ratelimit.Config{AuthRPS: 100, AuthBurst: 100, AnonRPS: 100, AnonBurst: 100}, time.Minute, time.Now)
	t.Cleanup(func() { _ = rateLimiter.Close() })
	healthHandler := func(*connect.Server) {}
	handlers := []server.RPCHandlerFunc{
		func(s *connect.Server) {
			adminorganizerv1connect.RegisterOrganizerServiceHandler(s, rpc.NewAdminOrganizerHandler(organizerUC, logger))
		},
		func(s *connect.Server) {
			adminuserv1connect.RegisterUserServiceHandler(s, rpc.NewAdminUserHandler(userUC, logger))
		},
		func(s *connect.Server) {
			adminartistv1connect.RegisterArtistServiceHandler(s, rpc.NewAdminArtistHandler(artistUseCase, logger))
		},
	}
	cfg := config.ServerSettings{
		Host: "127.0.0.1", HandlerTimeout: 5 * time.Second, ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout: 2 * time.Second, IdleTimeout: 5 * time.Second,
	}
	srv := server.NewConnectServer(cfg, logger, auth.NewAuthFunc(validator, nil), rateLimiter, healthHandler,
		[]connect.ServerInterceptor{auth.NewRequireRoleInterceptor("admin")}, nil, handlers...)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func TestAdminServer_OrganizerDelete(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		organizerID *entityv1.OrganizerId
		setup       func(uc *usecasemocks.MockOrganizerUseCase)
		wantCode    connect.Code
	}{
		{
			// @spec components/adapter/admin/api/rpc/organizer "Admin deletes a deactivated Organizer"
			name:        "runs OrganizerUseCase.Delete and returns an empty response",
			organizerID: &entityv1.OrganizerId{Value: deleteOrganizerID},
			setup: func(uc *usecasemocks.MockOrganizerUseCase) {
				uc.EXPECT().Delete(mock.Anything, deleteOrganizerID).Return(nil).Once()
			},
		},
		{
			// @spec components/adapter/admin/api/rpc/organizer "Delete refused"
			name:        "returns FailedPrecondition when the usecase refuses",
			organizerID: &entityv1.OrganizerId{Value: deleteOrganizerID},
			setup: func(uc *usecasemocks.MockOrganizerUseCase) {
				uc.EXPECT().Delete(mock.Anything, deleteOrganizerID).
					Return(apperr.New(codes.FailedPrecondition, "organizer is not deactivated")).Once()
			},
			wantCode: connect.CodeFailedPrecondition,
		},
		{
			// @spec components/adapter/admin/api/rpc/organizer "Missing OrganizerId"
			name:     "returns InvalidArgument without an OrganizerId and runs no usecase",
			setup:    func(*usecasemocks.MockOrganizerUseCase) {},
			wantCode: connect.CodeInvalidArgument,
		},
		{
			name:        "returns InvalidArgument for a malformed OrganizerId and runs no usecase",
			organizerID: &entityv1.OrganizerId{Value: "not-a-uuid"},
			setup:       func(*usecasemocks.MockOrganizerUseCase) {},
			wantCode:    connect.CodeInvalidArgument,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			organizerUC := usecasemocks.NewMockOrganizerUseCase(t)
			tt.setup(organizerUC)
			ts := newTestAdminDeleteServer(t, organizerUC, usecasemocks.NewMockUserUseCase(t))

			req := &adminorganizerv1.DeleteRequest{OrganizerId: tt.organizerID}
			_, err := adminorganizerv1connect.NewOrganizerServiceClient(connect.NewClient(connecthttp.NewTransport(ts.Client(), ts.URL))).Delete(withBearer(context.Background(), deleteAdminToken), req)

			if tt.wantCode == 0 {
				assert.NoError(t, err)
				return
			}
			assert.Equal(t, tt.wantCode, connect.CodeOf(err))
		})
	}
}

func TestAdminServer_UserDelete(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		token    string
		userID   *entityv1.UserId
		setup    func(uc *usecasemocks.MockUserUseCase)
		wantCode connect.Code
	}{
		{
			// @spec components/adapter/admin/api/rpc/user "Not signed in"
			name:     "returns Unauthenticated without a sign-in and runs no usecase",
			userID:   &entityv1.UserId{Value: deleteUserID},
			setup:    func(*usecasemocks.MockUserUseCase) {},
			wantCode: connect.CodeUnauthenticated,
		},
		{
			// @spec components/adapter/admin/api/rpc/user "Non-admin"
			name:     "returns PermissionDenied for a non-admin and runs no usecase",
			token:    deleteNonAdminToken,
			userID:   &entityv1.UserId{Value: deleteUserID},
			setup:    func(*usecasemocks.MockUserUseCase) {},
			wantCode: connect.CodePermissionDenied,
		},
		{
			// @spec components/adapter/admin/api/rpc/user "Admin removes a test user"
			name:   "runs UserUseCase.Delete and returns an empty response",
			token:  deleteAdminToken,
			userID: &entityv1.UserId{Value: deleteUserID},
			setup: func(uc *usecasemocks.MockUserUseCase) {
				uc.EXPECT().Delete(mock.Anything, deleteUserID).Return(nil).Once()
			},
		},
		{
			// @spec components/adapter/admin/api/rpc/user "Missing UserId"
			name:     "returns InvalidArgument without a UserId and runs no usecase",
			token:    deleteAdminToken,
			setup:    func(*usecasemocks.MockUserUseCase) {},
			wantCode: connect.CodeInvalidArgument,
		},
		{
			name:     "returns InvalidArgument for a UserId that is not a UUID and runs no usecase",
			token:    deleteAdminToken,
			userID:   &entityv1.UserId{Value: "not-a-uuid"},
			setup:    func(*usecasemocks.MockUserUseCase) {},
			wantCode: connect.CodeInvalidArgument,
		},
		{
			// @spec components/adapter/admin/api/rpc/user "User holds a ticket"
			name:   "returns FailedPrecondition when the usecase refuses",
			token:  deleteAdminToken,
			userID: &entityv1.UserId{Value: deleteUserID},
			setup: func(uc *usecasemocks.MockUserUseCase) {
				uc.EXPECT().Delete(mock.Anything, deleteUserID).
					Return(apperr.New(codes.FailedPrecondition, "user holds an issued ticket")).Once()
			},
			wantCode: connect.CodeFailedPrecondition,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			userUC := usecasemocks.NewMockUserUseCase(t)
			tt.setup(userUC)
			ts := newTestAdminDeleteServer(t, usecasemocks.NewMockOrganizerUseCase(t), userUC)

			req := &adminuserv1.DeleteRequest{UserId: tt.userID}
			_, err := adminuserv1connect.NewUserServiceClient(connect.NewClient(connecthttp.NewTransport(ts.Client(), ts.URL))).Delete(withBearer(context.Background(), tt.token), req)

			if tt.wantCode == 0 {
				assert.NoError(t, err)
				return
			}
			assert.Equal(t, tt.wantCode, connect.CodeOf(err))
		})
	}
}

func TestAdminServer_UserGetByEmail(t *testing.T) {
	t.Parallel()

	const fanEmail = "fan@example.com"
	fan := &entity.User{ID: deleteUserID, Email: fanEmail, ProviderUserID: "zitadel-fan-1", DisplayName: new("りん")}
	tests := []struct {
		name         string
		token        string
		email        *entityv1.Email
		setup        func(uc *usecasemocks.MockUserUseCase)
		wantCode     connect.Code
		wantBlockers []*entityv1.DeletionBlocker
	}{
		{
			// @spec components/adapter/admin/api/rpc/user "Non-admin looks up a user"
			name:     "returns PermissionDenied for a non-admin and runs no usecase",
			token:    deleteNonAdminToken,
			email:    &entityv1.Email{Value: fanEmail},
			setup:    func(*usecasemocks.MockUserUseCase) {},
			wantCode: connect.CodePermissionDenied,
		},
		{
			// @spec components/adapter/admin/api/rpc/user "Admin finds a fan"
			name:  "returns the User with its upcoming ticket blocker",
			token: deleteAdminToken,
			email: &entityv1.Email{Value: fanEmail},
			setup: func(uc *usecasemocks.MockUserUseCase) {
				uc.EXPECT().GetByEmail(mock.Anything, fanEmail).Return(fan, nil).Once()
				uc.EXPECT().ListDeletionBlockers(mock.Anything, deleteUserID).
					Return([]entity.DeletionBlocker{{Kind: entity.DeletionBlockerKindUpcomingTicket, Count: 2}}, nil).Once()
			},
			wantBlockers: []*entityv1.DeletionBlocker{{Kind: entityv1.DeletionBlocker_KIND_UPCOMING_TICKET, Count: 2}},
		},
		{
			// @spec components/adapter/admin/api/rpc/user "Fan with nothing in progress"
			name:  "returns the User and no blocker",
			token: deleteAdminToken,
			email: &entityv1.Email{Value: fanEmail},
			setup: func(uc *usecasemocks.MockUserUseCase) {
				uc.EXPECT().GetByEmail(mock.Anything, fanEmail).Return(fan, nil).Once()
				uc.EXPECT().ListDeletionBlockers(mock.Anything, deleteUserID).Return([]entity.DeletionBlocker{}, nil).Once()
			},
			wantBlockers: []*entityv1.DeletionBlocker{},
		},
		{
			// @spec components/adapter/admin/api/rpc/user "Unregistered address"
			name:  "returns NotFound for an address no User has",
			token: deleteAdminToken,
			email: &entityv1.Email{Value: "nobody@example.com"},
			setup: func(uc *usecasemocks.MockUserUseCase) {
				uc.EXPECT().GetByEmail(mock.Anything, "nobody@example.com").
					Return(nil, apperr.New(codes.NotFound, "user not found")).Once()
			},
			wantCode: connect.CodeNotFound,
		},
		{
			// @spec components/adapter/admin/api/rpc/user "Malformed address"
			name:     "returns InvalidArgument for a malformed address and runs no usecase",
			token:    deleteAdminToken,
			email:    &entityv1.Email{Value: "not-an-address"},
			setup:    func(*usecasemocks.MockUserUseCase) {},
			wantCode: connect.CodeInvalidArgument,
		},
		{
			name:     "returns InvalidArgument without an address and runs no usecase",
			token:    deleteAdminToken,
			setup:    func(*usecasemocks.MockUserUseCase) {},
			wantCode: connect.CodeInvalidArgument,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			userUC := usecasemocks.NewMockUserUseCase(t)
			tt.setup(userUC)
			ts := newTestAdminDeleteServer(t, usecasemocks.NewMockOrganizerUseCase(t), userUC)

			req := &adminuserv1.GetByEmailRequest{Email: tt.email}
			resp, err := adminuserv1connect.NewUserServiceClient(connect.NewClient(connecthttp.NewTransport(ts.Client(), ts.URL))).GetByEmail(withBearer(context.Background(), tt.token), req)

			if tt.wantCode != 0 {
				assert.Equal(t, tt.wantCode, connect.CodeOf(err))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, deleteUserID, resp.GetUser().GetId().GetValue())
			assert.Equal(t, fanEmail, resp.GetUser().GetEmail().GetValue())
			assert.Equal(t, "りん", resp.GetUser().GetDisplayName().GetValue())
			require.Len(t, resp.GetBlockers(), len(tt.wantBlockers))
			for i, want := range tt.wantBlockers {
				assert.Equal(t, want.GetKind(), resp.GetBlockers()[i].GetKind())
				assert.Equal(t, want.GetCount(), resp.GetBlockers()[i].GetCount())
			}
		})
	}
}

func TestAdminServer_OnlyAdminsManageOrganizers(t *testing.T) {
	t.Parallel()

	client := func(t *testing.T) (adminorganizerv1connect.OrganizerServiceClient, *usecasemocks.MockOrganizerUseCase) {
		t.Helper()
		// The strict mock fails the test if any OrganizerUseCase method runs.
		uc := usecasemocks.NewMockOrganizerUseCase(t)
		ts := newTestAdminDeleteServer(t, uc, usecasemocks.NewMockUserUseCase(t))
		return adminorganizerv1connect.NewOrganizerServiceClient(connect.NewClient(connecthttp.NewTransport(ts.Client(), ts.URL))), uc
	}

	t.Run("not signed in", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/admin/api/rpc/organizer "Not signed in"
		c, _ := client(t)
		req := &adminorganizerv1.ListRequest{}

		_, err := c.List(context.Background(), req)

		assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
	})

	t.Run("non-admin cannot create an organizer", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/admin/api/rpc/organizer "Non-admin cannot create an Organizer"
		c, _ := client(t)
		req := &adminorganizerv1.CreateRequest{
			Name:       &entityv1.OrganizerName{Value: "Acme Music"},
			ShortName:  &entityv1.OrganizerShortName{Value: "acme-music"},
			OwnerEmail: &entityv1.Email{Value: "band@example.com"},
		}

		_, err := c.Create(withBearer(context.Background(), deleteNonAdminToken), req)

		assert.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err))
	})

	t.Run("non-admin cannot list or read organizers", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/admin/api/rpc/organizer "Non-admin cannot list Organizers"
		c, _ := client(t)
		list := &adminorganizerv1.ListRequest{}
		get := &adminorganizerv1.GetRequest{OrganizerId: &entityv1.OrganizerId{Value: deleteOrganizerID}}

		_, listErr := c.List(withBearer(context.Background(), deleteNonAdminToken), list)
		_, getErr := c.Get(withBearer(context.Background(), deleteNonAdminToken), get)

		assert.Equal(t, connect.CodePermissionDenied, connect.CodeOf(listErr))
		assert.Equal(t, connect.CodePermissionDenied, connect.CodeOf(getErr))
	})
}

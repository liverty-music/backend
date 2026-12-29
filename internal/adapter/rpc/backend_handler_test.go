package rpc_test

import (
	"context"
	"testing"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	backendorganizationv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/backend/organization/v1"
	backenduserv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/backend/user/v1"
	"github.com/liverty-music/backend/internal/adapter/rpc"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

var backendUserID = &entityv1.User_ProviderUserId{Value: "zitadel-user-1"}

func TestBackendUserHandler(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("SendEmailVerification returns the address and the issued code", func(t *testing.T) {
		t.Parallel()
		ev := ucmocks.NewMockIdentityUserUseCase(t)
		ev.EXPECT().IssueEmailVerificationCode(mock.Anything, "zitadel-user-1").Return("fan@example.com", "ABC123", nil).Once()

		resp, err := rpc.NewBackendUserHandler(ev).SendEmailVerification(ctx, &backenduserv1.SendEmailVerificationRequest{ProviderUserId: backendUserID})

		require.NoError(t, err)
		assert.Equal(t, "fan@example.com", resp.GetEmail().GetValue())
		assert.Equal(t, "ABC123", resp.GetCode().GetValue())
	})

	t.Run("SendEmailVerification keeps Unavailable", func(t *testing.T) {
		t.Parallel()
		ev := ucmocks.NewMockIdentityUserUseCase(t)
		ev.EXPECT().IssueEmailVerificationCode(mock.Anything, "zitadel-user-1").Return("", "", apperr.New(codes.Unavailable, "down")).Once()

		_, err := rpc.NewBackendUserHandler(ev).SendEmailVerification(ctx, &backenduserv1.SendEmailVerificationRequest{ProviderUserId: backendUserID})

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("ResendEmailVerification returns the address and a fresh code", func(t *testing.T) {
		t.Parallel()
		ev := ucmocks.NewMockIdentityUserUseCase(t)
		ev.EXPECT().IssueEmailVerificationCode(mock.Anything, "zitadel-user-1").Return("fan@example.com", "NEW456", nil).Once()

		resp, err := rpc.NewBackendUserHandler(ev).ResendEmailVerification(ctx, &backenduserv1.ResendEmailVerificationRequest{ProviderUserId: backendUserID})

		require.NoError(t, err)
		assert.Equal(t, "NEW456", resp.GetCode().GetValue())
	})

	t.Run("ResendEmailVerification keeps FailedPrecondition for a verified address", func(t *testing.T) {
		t.Parallel()
		ev := ucmocks.NewMockIdentityUserUseCase(t)
		ev.EXPECT().IssueEmailVerificationCode(mock.Anything, "zitadel-user-1").Return("", "", apperr.New(codes.FailedPrecondition, "verified")).Once()

		_, err := rpc.NewBackendUserHandler(ev).ResendEmailVerification(ctx, &backenduserv1.ResendEmailVerificationRequest{ProviderUserId: backendUserID})

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	verifyCases := []struct {
		name    string
		err     error
		wantErr error
	}{
		{name: "VerifyEmail verifies with the code", err: nil},
		{name: "VerifyEmail keeps InvalidArgument for a wrong, expired or used code", err: apperr.New(codes.InvalidArgument, "bad code"), wantErr: apperr.ErrInvalidArgument},
		{name: "VerifyEmail keeps NotFound for an unknown identity", err: apperr.New(codes.NotFound, "gone"), wantErr: apperr.ErrNotFound},
		{name: "VerifyEmail keeps Unavailable", err: apperr.New(codes.Unavailable, "down"), wantErr: apperr.ErrUnavailable},
	}
	for _, tt := range verifyCases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ev := ucmocks.NewMockIdentityUserUseCase(t)
			ev.EXPECT().VerifyEmail(mock.Anything, "zitadel-user-1", "ABC123").Return(tt.err).Once()

			_, err := rpc.NewBackendUserHandler(ev).VerifyEmail(ctx, &backenduserv1.VerifyEmailRequest{
				ProviderUserId: backendUserID,
				Code:           &entityv1.EmailVerificationCode{Value: "ABC123"},
			})

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}
			assert.NoError(t, err)
		})
	}

	t.Run("IssuePasskeyRegistrationLink returns the verified address and the link", func(t *testing.T) {
		t.Parallel()
		links := ucmocks.NewMockIdentityUserUseCase(t)
		links.EXPECT().IssuePasskeyRegistrationLink(mock.Anything, "zitadel-user-1").
			Return("fan@example.com", "https://liverty-music.app/passkey/register?code=one-time", nil).Once()

		resp, err := rpc.NewBackendUserHandler(links).IssuePasskeyRegistrationLink(ctx, &backenduserv1.IssuePasskeyRegistrationLinkRequest{ProviderUserId: backendUserID})

		require.NoError(t, err)
		assert.Equal(t, "fan@example.com", resp.GetEmail().GetValue())
		assert.Equal(t, "https://liverty-music.app/passkey/register?code=one-time", resp.GetLink().GetValue())
	})

	t.Run("IssuePasskeyRegistrationLink keeps NotFound and FailedPrecondition", func(t *testing.T) {
		t.Parallel()
		for _, want := range []*apperr.AppErr{apperr.ErrNotFound, apperr.ErrFailedPrecondition} {
			links := ucmocks.NewMockIdentityUserUseCase(t)
			links.EXPECT().IssuePasskeyRegistrationLink(mock.Anything, "zitadel-user-1").Return("", "", apperr.New(want.Code, "refused")).Once()

			_, err := rpc.NewBackendUserHandler(links).IssuePasskeyRegistrationLink(ctx, &backenduserv1.IssuePasskeyRegistrationLinkRequest{ProviderUserId: backendUserID})

			assert.ErrorIs(t, err, want)
		}
	})

	t.Run("SetIdentityEmail passes the address and keeps the error code", func(t *testing.T) {
		t.Parallel()
		uc := ucmocks.NewMockIdentityUserUseCase(t)
		uc.EXPECT().SetIdentityEmail(mock.Anything, "zitadel-user-1", "new@example.com").Return(nil).Once()
		uc.EXPECT().SetIdentityEmail(mock.Anything, "zitadel-user-1", "taken@example.com").Return(apperr.New(codes.AlreadyExists, "taken")).Once()
		h := rpc.NewBackendUserHandler(uc)

		_, err := h.SetIdentityEmail(ctx, &backenduserv1.SetIdentityEmailRequest{ProviderUserId: backendUserID, Email: &entityv1.Email{Value: "new@example.com"}})
		assert.NoError(t, err)
		_, err = h.SetIdentityEmail(ctx, &backenduserv1.SetIdentityEmailRequest{ProviderUserId: backendUserID, Email: &entityv1.Email{Value: "taken@example.com"}})
		assert.ErrorIs(t, err, apperr.ErrAlreadyExists)
	})

	t.Run("DeleteIdentity removes the identity", func(t *testing.T) {
		t.Parallel()
		ir := ucmocks.NewMockIdentityUserUseCase(t)
		ir.EXPECT().DeleteIdentity(mock.Anything, "zitadel-user-1").Return(nil).Once()

		_, err := rpc.NewBackendUserHandler(ir).DeleteIdentity(ctx, &backenduserv1.DeleteIdentityRequest{ProviderUserId: backendUserID})

		assert.NoError(t, err)
	})
}

func TestBackendOrganizationHandler(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	shortName := &entityv1.OrganizerShortName{Value: "xx-records"}
	orgID := &entityv1.Organizer_ProviderOrganizerId{Value: "org-1"}

	t.Run("Create returns the new Organization's id", func(t *testing.T) {
		t.Parallel()
		orgs := ucmocks.NewMockIdentityOrganizationUseCase(t)
		orgs.EXPECT().Create(mock.Anything, "xx-records").Return("org-1", nil).Once()

		resp, err := rpc.NewBackendOrganizationHandler(orgs).Create(ctx, &backendorganizationv1.CreateRequest{ShortName: shortName})

		require.NoError(t, err)
		assert.Equal(t, "org-1", resp.GetProviderOrganizerId().GetValue())
	})

	t.Run("Create keeps AlreadyExists", func(t *testing.T) {
		t.Parallel()
		orgs := ucmocks.NewMockIdentityOrganizationUseCase(t)
		orgs.EXPECT().Create(mock.Anything, "xx-records").Return("", apperr.New(codes.AlreadyExists, "taken")).Once()

		_, err := rpc.NewBackendOrganizationHandler(orgs).Create(ctx, &backendorganizationv1.CreateRequest{ShortName: shortName})

		assert.ErrorIs(t, err, apperr.ErrAlreadyExists)
	})

	t.Run("Get finds the Organization by its name and keeps NotFound", func(t *testing.T) {
		t.Parallel()
		orgs := ucmocks.NewMockIdentityOrganizationUseCase(t)
		orgs.EXPECT().GetByName(mock.Anything, "xx-records").Return("org-1", nil).Once()
		orgs.EXPECT().GetByName(mock.Anything, "yy-records").Return("", apperr.New(codes.NotFound, "none")).Once()
		h := rpc.NewBackendOrganizationHandler(orgs)

		resp, err := h.Get(ctx, &backendorganizationv1.GetRequest{ShortName: shortName})
		require.NoError(t, err)
		assert.Equal(t, "org-1", resp.GetProviderOrganizerId().GetValue())

		_, err = h.Get(ctx, &backendorganizationv1.GetRequest{ShortName: &entityv1.OrganizerShortName{Value: "yy-records"}})
		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("Provision passes the Organization, short name and owner email", func(t *testing.T) {
		t.Parallel()
		orgs := ucmocks.NewMockIdentityOrganizationUseCase(t)
		orgs.EXPECT().Provision(mock.Anything, "org-1", "xx-records", "band@example.com").Return(nil).Once()

		_, err := rpc.NewBackendOrganizationHandler(orgs).Provision(ctx, &backendorganizationv1.ProvisionRequest{
			ProviderOrganizerId: orgID,
			ShortName:           shortName,
			OwnerEmail:          &entityv1.Email{Value: "band@example.com"},
		})

		assert.NoError(t, err)
	})

	t.Run("DeactivateIdentities and Delete act on the Organization", func(t *testing.T) {
		t.Parallel()
		orgs := ucmocks.NewMockIdentityOrganizationUseCase(t)
		orgs.EXPECT().DeactivateIdentities(mock.Anything, "org-1").Return(nil).Once()
		orgs.EXPECT().Delete(mock.Anything, "org-1").Return(nil).Once()
		h := rpc.NewBackendOrganizationHandler(orgs)

		_, err := h.DeactivateIdentities(ctx, &backendorganizationv1.DeactivateIdentitiesRequest{ProviderOrganizerId: orgID})
		require.NoError(t, err)
		_, err = h.Delete(ctx, &backendorganizationv1.DeleteRequest{ProviderOrganizerId: orgID})
		assert.NoError(t, err)
	})
}

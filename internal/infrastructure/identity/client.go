// Package identity calls the identity service, the backend workload that holds
// the identity-provider credentials, over its cluster-internal Connect API. Its
// clients implement the same interfaces as the Zitadel clients they replace on
// the workflow worker and the admin console API, and return the same error
// codes, so the usecases do not change.
package identity

import (
	"context"
	"log/slog"

	backendorganizationv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/backend/organization/v1/organizationv1connect"
	backenduserv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/backend/user/v1/userv1connect"
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	backendorganizationv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/backend/organization/v1"
	backenduserv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/backend/user/v1"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/backendrpc"
	"github.com/liverty-music/backend/internal/infrastructure/mail"
)

// Compile-time interface compliance checks.
var (
	_ mail.EmailVerificationCodeIssuer   = (*UserClient)(nil)
	_ entity.EmailCodeVerifier           = (*UserClient)(nil)
	_ entity.IdentityRemover             = (*UserClient)(nil)
	_ entity.IdentityEmailSetter         = (*UserClient)(nil)
	_ mail.PasskeyRegistrationLinkIssuer = (*UserClient)(nil)
	_ entity.OrganizationRepository      = (*OrganizationClient)(nil)
)

// UserClient changes a fan's identity through the identity service's
// UserService. The workflow worker uses it for verification codes, passkey
// registration links, sign-in name changes and identity removal, and the fan
// API to verify an email address with a code.
type UserClient struct {
	client backenduserv1connect.UserServiceClient
}

// NewUserClient creates a UserClient for the identity service listener at
// baseURL.
func NewUserClient(baseURL string) *UserClient {
	return &UserClient{client: backenduserv1connect.NewUserServiceClient(backendrpc.NewClient(baseURL))}
}

func userIDOf(id string) *entityv1.User_ProviderUserId {
	return &entityv1.User_ProviderUserId{Value: id}
}

// IssueEmailVerificationCode implements [mail.EmailVerificationCodeIssuer]
// with SendEmailVerification. The code is a credential and is never logged.
func (c *UserClient) IssueEmailVerificationCode(ctx context.Context, providerUserID string) (address, code string, err error) {
	resp, err := c.client.SendEmailVerification(ctx, &backenduserv1.SendEmailVerificationRequest{ProviderUserId: userIDOf(providerUserID)})
	if err != nil {
		return "", "", backendrpc.ToAppErr(err, "send email verification code", slog.String("provider_user_id", providerUserID))
	}
	return resp.GetEmail().GetValue(), resp.GetCode().GetValue(), nil
}

// ReissueEmailVerificationCode implements [mail.EmailVerificationCodeIssuer]
// with ResendEmailVerification. The code is a credential and is never logged.
func (c *UserClient) ReissueEmailVerificationCode(ctx context.Context, providerUserID string) (address, code string, err error) {
	resp, err := c.client.ResendEmailVerification(ctx, &backenduserv1.ResendEmailVerificationRequest{ProviderUserId: userIDOf(providerUserID)})
	if err != nil {
		return "", "", backendrpc.ToAppErr(err, "resend email verification code", slog.String("provider_user_id", providerUserID))
	}
	return resp.GetEmail().GetValue(), resp.GetCode().GetValue(), nil
}

// VerifyEmail implements [entity.EmailCodeVerifier]. The code is never logged.
func (c *UserClient) VerifyEmail(ctx context.Context, providerUserID, code string) error {
	_, err := c.client.VerifyEmail(ctx, &backenduserv1.VerifyEmailRequest{
		ProviderUserId: userIDOf(providerUserID),
		Code:           &entityv1.EmailVerificationCode{Value: code},
	})
	if err != nil {
		return backendrpc.ToAppErr(err, "verify email", slog.String("provider_user_id", providerUserID))
	}
	return nil
}

// IssuePasskeyRegistrationLink implements [mail.PasskeyRegistrationLinkIssuer].
// The link is a credential and is never logged.
func (c *UserClient) IssuePasskeyRegistrationLink(ctx context.Context, providerUserID string) (address, link string, err error) {
	resp, err := c.client.IssuePasskeyRegistrationLink(ctx, &backenduserv1.IssuePasskeyRegistrationLinkRequest{ProviderUserId: userIDOf(providerUserID)})
	if err != nil {
		return "", "", backendrpc.ToAppErr(err, "issue passkey registration link", slog.String("provider_user_id", providerUserID))
	}
	return resp.GetEmail().GetValue(), resp.GetLink().GetValue(), nil
}

// SetIdentityEmail implements [entity.IdentityEmailSetter].
func (c *UserClient) SetIdentityEmail(ctx context.Context, providerUserID, email string) error {
	_, err := c.client.SetIdentityEmail(ctx, &backenduserv1.SetIdentityEmailRequest{
		ProviderUserId: userIDOf(providerUserID),
		Email:          &entityv1.Email{Value: email},
	})
	if err != nil {
		return backendrpc.ToAppErr(err, "set identity email", slog.String("provider_user_id", providerUserID))
	}
	return nil
}

// DeleteIdentity implements [entity.IdentityRemover].
func (c *UserClient) DeleteIdentity(ctx context.Context, providerUserID string) error {
	_, err := c.client.DeleteIdentity(ctx, &backenduserv1.DeleteIdentityRequest{ProviderUserId: userIDOf(providerUserID)})
	if err != nil {
		return backendrpc.ToAppErr(err, "delete identity", slog.String("provider_user_id", providerUserID))
	}
	return nil
}

// OrganizationClient creates, provisions and removes Organizers'
// Organizations through the identity service's OrganizationService, for the
// admin console API.
type OrganizationClient struct {
	client backendorganizationv1connect.OrganizationServiceClient
}

// NewOrganizationClient creates an OrganizationClient for the identity service
// listener at baseURL.
func NewOrganizationClient(baseURL string) *OrganizationClient {
	return &OrganizationClient{client: backendorganizationv1connect.NewOrganizationServiceClient(backendrpc.NewClient(baseURL))}
}

func organizerIDOf(id string) *entityv1.Organizer_ProviderOrganizerId {
	return &entityv1.Organizer_ProviderOrganizerId{Value: id}
}

// Create implements [entity.OrganizationRepository].
func (c *OrganizationClient) Create(ctx context.Context, shortName string) (string, error) {
	resp, err := c.client.Create(ctx, &backendorganizationv1.CreateRequest{ShortName: &entityv1.OrganizerShortName{Value: shortName}})
	if err != nil {
		return "", backendrpc.ToAppErr(err, "create organization", slog.String("short_name", shortName))
	}
	return resp.GetProviderOrganizerId().GetValue(), nil
}

// GetByName implements [entity.OrganizationRepository].
func (c *OrganizationClient) GetByName(ctx context.Context, shortName string) (string, error) {
	resp, err := c.client.Get(ctx, &backendorganizationv1.GetRequest{ShortName: &entityv1.OrganizerShortName{Value: shortName}})
	if err != nil {
		return "", backendrpc.ToAppErr(err, "get organization by name", slog.String("short_name", shortName))
	}
	return resp.GetProviderOrganizerId().GetValue(), nil
}

// Provision implements [entity.OrganizationRepository].
func (c *OrganizationClient) Provision(ctx context.Context, providerOrganizerID, shortName, ownerEmail string) error {
	_, err := c.client.Provision(ctx, &backendorganizationv1.ProvisionRequest{
		ProviderOrganizerId: organizerIDOf(providerOrganizerID),
		ShortName:           &entityv1.OrganizerShortName{Value: shortName},
		OwnerEmail:          &entityv1.Email{Value: ownerEmail},
	})
	if err != nil {
		return backendrpc.ToAppErr(err, "provision organization", slog.String("provider_organizer_id", providerOrganizerID))
	}
	return nil
}

// DeactivateIdentities implements [entity.OrganizationRepository].
func (c *OrganizationClient) DeactivateIdentities(ctx context.Context, providerOrganizerID string) error {
	_, err := c.client.DeactivateIdentities(ctx, &backendorganizationv1.DeactivateIdentitiesRequest{ProviderOrganizerId: organizerIDOf(providerOrganizerID)})
	if err != nil {
		return backendrpc.ToAppErr(err, "deactivate organization identities", slog.String("provider_organizer_id", providerOrganizerID))
	}
	return nil
}

// Delete implements [entity.OrganizationRepository].
func (c *OrganizationClient) Delete(ctx context.Context, providerOrganizerID string) error {
	_, err := c.client.Delete(ctx, &backendorganizationv1.DeleteRequest{ProviderOrganizerId: organizerIDOf(providerOrganizerID)})
	if err != nil {
		return backendrpc.ToAppErr(err, "delete organization", slog.String("provider_organizer_id", providerOrganizerID))
	}
	return nil
}

package rpc

import (
	"context"

	backenduserv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/backend/user/v1/userv1connect"
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	backenduserv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/backend/user/v1"

	"github.com/liverty-music/backend/internal/usecase"
)

// Compile-time assertion that BackendUserHandler satisfies the generated interface.
var _ backenduserv1connect.UserServiceHandler = (*BackendUserHandler)(nil)

// BackendUserHandler implements the identity service's UserService, which the
// workflow worker calls to change a fan's identity at the
// identity provider. The identity service holds the identity-provider
// credentials and has no business rules of its own, so each method calls the
// IdentityUserUseCase, which passes it to one identity-provider port, and
// maps its result. Which caller may call which
// procedure is enforced by each listener's allowlist, and the request is
// validated by the server's protovalidate interceptor.
type BackendUserHandler struct {
	identityUC usecase.IdentityUserUseCase
}

// NewBackendUserHandler creates a new BackendUserHandler.
func NewBackendUserHandler(identityUC usecase.IdentityUserUseCase) *BackendUserHandler {
	return &BackendUserHandler{identityUC: identityUC}
}

// IssuePasskeyRegistrationLink returns a passkey registration link for the
// identity. The link is a credential and is never logged.
func (h *BackendUserHandler) IssuePasskeyRegistrationLink(ctx context.Context, req *backenduserv1.IssuePasskeyRegistrationLinkRequest) (*backenduserv1.IssuePasskeyRegistrationLinkResponse, error) {
	link, err := h.identityUC.IssuePasskeyRegistrationLink(ctx, req.GetProviderUserId().GetValue())
	if err != nil {
		return nil, err
	}
	return &backenduserv1.IssuePasskeyRegistrationLinkResponse{
		Link: &entityv1.Url{Value: link},
	}, nil
}

// SetIdentityEmail gives the identity the address, as its email and as its
// sign-in name, verified. The identity provider sends no email.
func (h *BackendUserHandler) SetIdentityEmail(ctx context.Context, req *backenduserv1.SetIdentityEmailRequest) (*backenduserv1.SetIdentityEmailResponse, error) {
	if err := h.identityUC.SetIdentityEmail(ctx, req.GetProviderUserId().GetValue(), req.GetEmail().GetValue()); err != nil {
		return nil, err
	}
	return &backenduserv1.SetIdentityEmailResponse{}, nil
}

// DeleteIdentity removes the identity. An identity already gone counts as
// removed.
func (h *BackendUserHandler) DeleteIdentity(ctx context.Context, req *backenduserv1.DeleteIdentityRequest) (*backenduserv1.DeleteIdentityResponse, error) {
	if err := h.identityUC.DeleteIdentity(ctx, req.GetProviderUserId().GetValue()); err != nil {
		return nil, err
	}
	return &backenduserv1.DeleteIdentityResponse{}, nil
}

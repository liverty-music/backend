package rpc

import (
	"context"

	emailverificationv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/email_verification/v1/email_verificationv1connect"
	emailverificationv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/email_verification/v1"

	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
)

var _ emailverificationv1connect.EmailVerificationServiceHandler = (*EmailVerificationHandler)(nil)

// EmailVerificationHandler implements the EmailVerificationService. Every call
// acts on the signed-in caller's own User: no request names a User or an
// EmailVerification. The requests are validated by the server's protovalidate
// interceptor: an address is well formed and carries a proof of sign-in, and a
// code is 6 digits.
type EmailVerificationHandler struct {
	users         usecase.UserUseCase
	verifications usecase.EmailVerificationUseCase
	freshSignIn   FreshSignInVerifier
}

// NewEmailVerificationHandler creates an EmailVerificationHandler. freshSignIn
// checks the proof Create asks for with an address.
func NewEmailVerificationHandler(users usecase.UserUseCase, verifications usecase.EmailVerificationUseCase, freshSignIn FreshSignInVerifier) *EmailVerificationHandler {
	return &EmailVerificationHandler{users: users, verifications: verifications, freshSignIn: freshSignIn}
}

// caller resolves the signed-in caller's User and their identity.
func (h *EmailVerificationHandler) caller(ctx context.Context) (*entity.User, string, error) {
	providerUserID, err := pb.GetExternalUserID(ctx)
	if err != nil {
		return nil, "", err
	}
	user, err := h.users.ResolveCaller(ctx, providerUserID)
	if err != nil {
		return nil, "", err
	}
	return user, providerUserID, nil
}

// Create starts the confirmation of the caller's own email or, with an
// address and a sign-in within the last 5 minutes, of another one.
func (h *EmailVerificationHandler) Create(ctx context.Context, req *emailverificationv1.CreateRequest) (*emailverificationv1.CreateResponse, error) {
	user, providerUserID, err := h.caller(ctx)
	if err != nil {
		return nil, err
	}
	var address *string
	if req.HasEmail() {
		if err := h.freshSignIn.VerifyFreshSignIn(ctx, req.GetIdToken(), providerUserID); err != nil {
			return nil, err
		}
		address = new(req.GetEmail().GetValue())
	}
	v, err := h.verifications.Create(ctx, user.ID, address)
	if err != nil {
		return nil, err
	}
	return &emailverificationv1.CreateResponse{EmailVerification: pb.FromEmailVerification(v)}, nil
}

// Get returns the caller's EmailVerification while its code still works.
func (h *EmailVerificationHandler) Get(ctx context.Context, _ *emailverificationv1.GetRequest) (*emailverificationv1.GetResponse, error) {
	user, _, err := h.caller(ctx)
	if err != nil {
		return nil, err
	}
	v, err := h.verifications.Get(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	return &emailverificationv1.GetResponse{EmailVerification: pb.FromEmailVerification(v)}, nil
}

// Confirm makes the address of the caller's EmailVerification their verified
// email when the code is right. The code is never logged.
func (h *EmailVerificationHandler) Confirm(ctx context.Context, req *emailverificationv1.ConfirmRequest) (*emailverificationv1.ConfirmResponse, error) {
	user, _, err := h.caller(ctx)
	if err != nil {
		return nil, err
	}
	confirmed, err := h.verifications.Confirm(ctx, user.ID, req.GetCode().GetValue())
	if err != nil {
		return nil, err
	}
	return &emailverificationv1.ConfirmResponse{User: pb.FromUser(confirmed)}, nil
}

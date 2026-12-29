package zitadel

import (
	"context"
	"log/slog"

	zitadelconn "github.com/zitadel/zitadel-go/v3/pkg/client/zitadel"
	userpb "github.com/zitadel/zitadel-go/v3/pkg/client/zitadel/user/v2"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/zitadel/route"
)

// IdentityUpdateClient is the subset of the v2 UserServiceClient the
// IdentityEmailSetter uses.
type IdentityUpdateClient interface {
	UpdateUser(ctx context.Context, in *userpb.UpdateUserRequest, opts ...grpc.CallOption) (*userpb.UpdateUserResponse, error)
}

var _ entity.IdentityEmailSetter = (*IdentityEmailSetter)(nil)

// IdentityEmailSetter gives a fan's identity the email their account has,
// through the v2 User Service. It authenticates as the backend-app machine
// user, whose ORG_USER_MANAGER membership on the product org carries
// user.write.
type IdentityEmailSetter struct {
	client IdentityUpdateClient
	logger *logging.Logger
}

// NewIdentityEmailSetter creates an IdentityEmailSetter that authenticates to
// the Zitadel API using a machine user's private key JWT, like
// NewEmailVerifier. Construction makes no network request.
func NewIdentityEmailSetter(ctx context.Context, r route.Route, keyPath string, logger *logging.Logger, opts ...zitadelconn.Option) (*IdentityEmailSetter, error) {
	conn, err := dial(ctx, r, keyPath, opts...)
	if err != nil {
		return nil, err
	}
	return NewIdentityEmailSetterWithClient(userpb.NewUserServiceClient(conn.ClientConn), logger), nil
}

// NewIdentityEmailSetterWithClient creates an IdentityEmailSetter around the
// given client instead of a live Zitadel connection (used by tests).
func NewIdentityEmailSetterWithClient(client IdentityUpdateClient, logger *logging.Logger) *IdentityEmailSetter {
	return &IdentityEmailSetter{client: client, logger: logger}
}

// SetIdentityEmail implements [entity.IdentityEmailSetter] with one
// UpdateUser call, which changes the username and the address together or not
// at all. The address is marked verified, so Zitadel sends no email.
func (s *IdentityEmailSetter) SetIdentityEmail(ctx context.Context, providerUserID, email string) error {
	attrs := slog.String("provider_user_id", providerUserID)
	_, err := s.client.UpdateUser(ctx, &userpb.UpdateUserRequest{
		UserId:   providerUserID,
		Username: &email,
		UserType: &userpb.UpdateUserRequest_Human_{Human: &userpb.UpdateUserRequest_Human{
			Email: &userpb.SetHumanEmail{
				Email:        email,
				Verification: &userpb.SetHumanEmail_IsVerified{IsVerified: true},
			},
		}},
	})
	if err != nil {
		if status.Code(err) == grpccodes.AlreadyExists {
			return apperr.Wrap(err, codes.AlreadyExists, "another identity has the sign-in name", attrs)
		}
		return wrapGRPC(err, "set identity email", attrs)
	}
	s.logger.Info(ctx, "identity email set", attrs)
	return nil
}

package zitadel_test

import (
	"context"
	"testing"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	userpb "github.com/zitadel/zitadel-go/v3/pkg/client/zitadel/user/v2"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	infrazitadel "github.com/liverty-music/backend/internal/infrastructure/zitadel"
)

// stubIdentityUpdateClient records the UpdateUser requests and returns err.
type stubIdentityUpdateClient struct {
	requests []*userpb.UpdateUserRequest
	err      error
}

func (s *stubIdentityUpdateClient) UpdateUser(_ context.Context, in *userpb.UpdateUserRequest, _ ...grpc.CallOption) (*userpb.UpdateUserResponse, error) {
	s.requests = append(s.requests, in)
	if s.err != nil {
		return nil, s.err
	}
	return &userpb.UpdateUserResponse{}, nil
}

func newIdentityEmailSetter(t *testing.T, stub *stubIdentityUpdateClient) *infrazitadel.IdentityEmailSetter {
	t.Helper()
	logger, err := logging.New()
	require.NoError(t, err)
	return infrazitadel.NewIdentityEmailSetterWithClient(stub, logger)
}

// @spec components/entity/user/set-identity-email "New address"
// @spec components/entity/user/set-identity-email "Set twice"
func TestIdentityEmailSetter_SetIdentityEmail(t *testing.T) {
	t.Parallel()
	stub := &stubIdentityUpdateClient{}
	s := newIdentityEmailSetter(t, stub)

	require.NoError(t, s.SetIdentityEmail(context.Background(), "sub-1", "new@example.com"))
	require.NoError(t, s.SetIdentityEmail(context.Background(), "sub-1", "new@example.com"))

	require.Len(t, stub.requests, 2)
	for _, req := range stub.requests {
		assert.Equal(t, "sub-1", req.GetUserId())
		assert.Equal(t, "new@example.com", req.GetUsername(), "the sign-in name")
		assert.Equal(t, "new@example.com", req.GetHuman().GetEmail().GetEmail())
		assert.True(t, req.GetHuman().GetEmail().GetIsVerified(), "verified, so no email is sent")
		assert.Nil(t, req.GetHuman().GetProfile(), "nothing else changes")
	}
}

func TestIdentityEmailSetter_Failures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want error
	}{
		// @spec components/entity/user/set-identity-email "Sign-in name taken"
		{name: "another identity has the sign-in name", err: grpcstatus.Error(grpccodes.AlreadyExists, "User already exists"), want: apperr.ErrAlreadyExists},
		// @spec components/entity/user/set-identity-email "Unknown identity"
		{name: "no identity has the id", err: grpcstatus.Error(grpccodes.NotFound, "user not found"), want: apperr.ErrNotFound},
		// @spec components/entity/user/set-identity-email "Identity provider down"
		{name: "zitadel is unavailable", err: grpcstatus.Error(grpccodes.Unavailable, "connection refused"), want: apperr.ErrUnavailable},
		{name: "any other failure", err: grpcstatus.Error(grpccodes.PermissionDenied, "no permission"), want: apperr.ErrInternal},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newIdentityEmailSetter(t, &stubIdentityUpdateClient{err: tt.err})

			err := s.SetIdentityEmail(context.Background(), "sub-1", "new@example.com")

			assert.ErrorIs(t, err, tt.want)
		})
	}
}

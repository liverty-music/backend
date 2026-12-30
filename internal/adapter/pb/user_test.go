package pb_test

import (
	"context"
	"testing"

	entitypb "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	userv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/user/v1"
	"connectrpc.com/connect/v2"
	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/authctx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func TestGetExternalUserID(t *testing.T) {
	t.Parallel()

	type args struct {
		ctx context.Context
	}
	tests := []struct {
		name    string
		args    args
		want    string
		wantErr error
	}{
		{
			name: "valid claims with non-empty Sub",
			args: args{
				ctx: authctx.WithClaims(context.Background(), &authctx.Claims{Sub: "ext-user-123"}),
			},
			want:    "ext-user-123",
			wantErr: nil,
		},
		{
			name: "missing claims in context",
			args: args{
				ctx: context.Background(),
			},
			want:    "",
			wantErr: connect.NewError(connect.CodeUnauthenticated, ""),
		},
		{
			name: "nil claims in context",
			args: args{
				ctx: authctx.WithClaims(context.Background(), nil),
			},
			want:    "",
			wantErr: connect.NewError(connect.CodeUnauthenticated, ""),
		},
		{
			name: "empty Sub claim",
			args: args{
				ctx: authctx.WithClaims(context.Background(), &authctx.Claims{Sub: "", Email: "test@example.com"}),
			},
			want:    "",
			wantErr: connect.NewError(connect.CodeUnauthenticated, ""),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := pb.GetExternalUserID(tt.args.ctx)

			if tt.wantErr == nil {
				assert.NoError(t, err)
				assert.Equal(t, tt.want, got)
			} else {
				assert.Error(t, err)
				var connectErr *connect.Error
				assert.ErrorAs(t, err, &connectErr)
				assert.Equal(t, connect.CodeUnauthenticated, connectErr.Code())
			}
		})
	}
}

func TestFromUser(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                  string
		user                  *entity.User
		wantNil               bool
		wantPreferredLanguage string // empty when field not yet set (pre-BSR-gen)
	}{
		{
			name:    "nil user returns nil",
			user:    nil,
			wantNil: true,
		},
		{
			name: "user with preferred_language populated",
			user: &entity.User{
				ID:                "u-1",
				Email:             "test@example.com",
				ProviderUserID:    "ext-1",
				PreferredLanguage: "ja",
			},
			wantPreferredLanguage: "ja",
		},
		{
			name: "user with empty preferred_language (legacy / not-yet-backfilled row)",
			user: &entity.User{
				ID:                "u-2",
				Email:             "legacy@example.com",
				ProviderUserID:    "ext-2",
				PreferredLanguage: "",
			},
			wantPreferredLanguage: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			pb := pb.FromUser(tt.user)

			if tt.wantNil {
				assert.Nil(t, pb)
				return
			}
			require.NotNil(t, pb)
			assert.Equal(t, tt.user.ID, pb.GetId().GetValue())
			assert.Equal(t, tt.user.Email, pb.GetEmail().GetValue())
			assert.Equal(t, tt.user.ProviderUserID, pb.GetProviderUserId().GetValue())
			assert.Equal(t, tt.wantPreferredLanguage, pb.GetPreferredLanguage())
		})
	}
}

func TestUserToProto_ProfileFields(t *testing.T) {
	t.Parallel()

	t.Run("user with home and language", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/rpc/user "User with home and language"
		pb := pb.FromUser(&entity.User{
			ID: "u-1", PreferredLanguage: "ja",
			Home: &entity.Home{CountryCode: "JP", Level1: "JP-13", ReferencePoint: &entity.Coordinates{Latitude: 35.69, Longitude: 139.69}},
		})

		assert.Equal(t, "ja", pb.GetPreferredLanguage())
		// The Home carries its codes only; the reference point stays on the server.
		assert.True(t, proto.Equal(&entitypb.Home{CountryCode: "JP", Level_1: "JP-13"}, pb.GetHome()))
	})

	t.Run("user without optional values", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/rpc/user "User without optional values"
		pb := pb.FromUser(&entity.User{ID: "u-1", PreferredLanguage: "en"})

		assert.Equal(t, "en", pb.GetPreferredLanguage())
		assert.Nil(t, pb.GetHome())
		assert.Nil(t, pb.GetFullName())
		assert.Nil(t, pb.GetPhoneNumber())
		assert.False(t, pb.HasDisplayName())
	})

	t.Run("display name on another device", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/rpc/user "Display name on another device"
		pb := pb.FromUser(&entity.User{ID: "u-1", DisplayName: new("りん")})

		assert.Equal(t, "りん", pb.GetDisplayName().GetValue())
	})

	t.Run("returning fan", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/rpc/user "Returning fan"
		pb := pb.FromUser(&entity.User{
			ID:          "u-1",
			FullName:    new("山田 花子"),
			PhoneNumber: new("+819012345678"),
		})

		assert.Equal(t, "山田 花子", pb.GetFullName().GetValue())
		assert.Equal(t, "+819012345678", pb.GetPhoneNumber().GetValue())
	})
}

func TestNewUserFromCreateRequest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		claims   *authctx.Claims
		req      *userv1.CreateRequest
		wantNil  bool
		wantLang string
	}{
		{
			name:    "nil claims returns nil",
			claims:  nil,
			req:     &userv1.CreateRequest{},
			wantNil: true,
		},
		{
			name: "carries preferred_language from request",
			claims: &authctx.Claims{
				Sub:   "ext-123",
				Email: "user@example.com",
			},
			req: func() *userv1.CreateRequest {
				r := &userv1.CreateRequest{}
				r.SetPreferredLanguage("ja")
				return r
			}(),
			wantLang: "ja",
		},
		{
			name: "absent preferred_language is propagated as empty string",
			claims: &authctx.Claims{
				Sub:   "ext-456",
				Email: "empty@example.com",
			},
			req:      &userv1.CreateRequest{},
			wantLang: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := pb.NewUserFromCreateRequest(tt.claims, tt.req)

			if tt.wantNil {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			assert.Equal(t, tt.claims.Sub, got.ProviderUserID)
			assert.Equal(t, tt.claims.Email, got.Email)
			assert.Nil(t, got.DisplayName)
			assert.Equal(t, tt.wantLang, got.PreferredLanguage)
		})
	}
}

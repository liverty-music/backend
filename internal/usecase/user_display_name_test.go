package usecase_test

import (
	"context"
	"strings"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestUserUseCase_SetDisplayName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tests := []struct {
		name        string
		displayName *string
		stored      *entity.User
		err         error
		wantErr     error
	}{
		{
			// @spec components/usecase/user/set-display-name "Set"
			name:        "set",
			displayName: new("りん"),
			stored:      &entity.User{ID: "user-1", DisplayName: new("りん")},
		},
		{
			// @spec components/usecase/user/set-display-name "Removed"
			name:   "removed",
			stored: &entity.User{ID: "user-1"},
		},
		{
			// @spec components/usecase/user/set-display-name "Invalid display name"
			name:        "invalid display name",
			displayName: new(strings.Repeat("a", 21)),
			err:         apperr.New(codes.InvalidArgument, "display name must be 1 to 20 characters"),
			wantErr:     apperr.ErrInvalidArgument,
		},
		{
			// @spec components/usecase/user/set-display-name "Unknown user"
			name:        "unknown user",
			displayName: new("りん"),
			err:         apperr.New(codes.NotFound, "user not found"),
			wantErr:     apperr.ErrNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := newUserTestDeps(t)
			d.repo.EXPECT().UpdateDisplayName(mock.Anything, "user-1", tt.displayName).Return(tt.stored, tt.err).Once()

			got, err := d.uc.SetDisplayName(ctx, "user-1", tt.displayName)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.stored, got)
		})
	}
}

func TestUserUseCase_Create_DisplayName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// @spec components/usecase/user/create "Invalid display name"
	t.Run("nothing is stored for an invalid display name", func(t *testing.T) {
		t.Parallel()
		// The repository mock fails the test if anything is stored.
		d := newUserTestDeps(t)

		_, err := d.uc.Create(ctx, &entity.NewUser{
			ProviderUserID: "ext-1", Email: "fan@example.com", PreferredLanguage: "ja",
			DisplayName: new(strings.Repeat("a", 21)),
		})

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	// @spec components/usecase/user/create "Display name given for an existing User"
	t.Run("an existing user keeps having none", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		params := &entity.NewUser{ProviderUserID: "ext-1", Email: "fan@example.com", PreferredLanguage: "ja", DisplayName: new("りん")}
		existing := &entity.User{ID: "user-1", ProviderUserID: "ext-1", Email: "fan@example.com", PreferredLanguage: "ja"}
		d.repo.EXPECT().Create(mock.Anything, params).Return(nil, apperr.New(codes.AlreadyExists, "duplicate user")).Once()
		d.repo.EXPECT().GetByProviderUserID(mock.Anything, "ext-1").Return(existing, nil).Once()

		got, err := d.uc.Create(ctx, params)

		require.NoError(t, err)
		assert.Nil(t, got.DisplayName)
	})
}

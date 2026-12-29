package rdb_test

import (
	"context"
	"testing"
	"time"

	userv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/user/v1"
	"github.com/google/uuid"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/mail"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/liverty-music/backend/pkg/authctx"
	"github.com/liverty-music/backend/pkg/config"
)

// A fan signed up with a mistyped address, so a stranger receives the code.
// The stranger cannot confirm the fan's EmailVerification with it, so the
// address stays unverified and no passkey recovery link is issued for it.
func TestEmailVerification_StrangerAtTheMistypedAddress(t *testing.T) {
	t.Parallel()
	// @spec stories/verify-email-address "Stranger at the mistyped address"
	db := newTestDB(t)
	ctx := context.Background()
	logger, err := logging.New()
	require.NoError(t, err)
	key := entity.EmailVerificationCodeKey("0123456789abcdef0123456789abcdef")

	users := rdb.NewUserRepository(db, testAnnouncer)
	verifications := rdb.NewEmailVerificationRepository(db, testAnnouncer)
	workflows := ucmocks.NewMockWorkflows(t)
	workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSendEmailVerification, mock.Anything, mock.Anything, mock.Anything).Return(nil).Once()
	uc := usecase.NewEmailVerificationUseCase(users, verifications, key, entitymocks.NewMockEmailVerificationMailer(t), nil,
		workflows, rdb.NewTransactor(db), time.Now, logger)

	fan := newVerificationFan(t, users, "")
	stranger := newVerificationFan(t, users, "")

	// The code goes to the fan's mistyped address, where the stranger reads it.
	sent, err := uc.Create(ctx, fan.ID, nil)
	require.NoError(t, err)

	// A confirmation is of the caller's own EmailVerification, and the
	// stranger has none.
	_, err = uc.Confirm(ctx, stranger.ID, sent.Code(key))
	require.ErrorIs(t, err, apperr.ErrFailedPrecondition)

	// The stranger asks for a recovery link for the address: the User found by
	// it is unverified, and no link is issued.
	found, err := users.GetByEmail(ctx, fan.Email)
	require.NoError(t, err)
	assert.Equal(t, fan.ID, found.ID)
	assert.False(t, found.EmailVerified, "the address stays unverified")
	// The mock fails the test when a link is issued.
	issuer := usecase.NewIdentityUserUseCase(nil, ucmocks.NewMockPasskeyRegistrationCodes(t), nil, nil)
	links := mail.NewPostmarkPasskeyRegistrationLinkSender(issuer, config.PostmarkConfig{}, logger)
	_, err = links.SendPasskeyRegistrationLink(ctx, entity.NewID(), found)
	assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
}

// The identity provider's flag says nothing about the product's: a User signed
// up with a token that calls the address verified has not confirmed a code.
func TestUserCreate_AddressVerifiedAtTheIdentityProviderOnly(t *testing.T) {
	t.Parallel()
	// @spec components/entity/user "Address verified at the identity provider only"
	db := newTestDB(t)
	ctx := context.Background()
	users := rdb.NewUserRepository(db, testAnnouncer)
	claims := &authctx.Claims{Sub: uuid.NewString(), Email: uuid.NewString() + "@example.test", Name: "fan", EmailVerified: true}

	created, err := users.Create(ctx, pb.NewUserFromCreateRequest(claims, &userv1.CreateRequest{PreferredLanguage: "ja"}))
	require.NoError(t, err)

	got, err := users.Get(ctx, created.ID)
	require.NoError(t, err)
	assert.False(t, got.EmailVerified)
}

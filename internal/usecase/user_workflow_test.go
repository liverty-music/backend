package usecase_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
)

// retryingFlow runs a step again while it fails with Unavailable or
// DeadlineExceeded, up to the step's limit of tries, as the workflow runtime
// does. It counts the tries and keeps the step's options.
type retryingFlow struct {
	inlineFlow
	tries   int
	options usecase.StepOptions
}

func (f *retryingFlow) Step(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	if name == "create email" {
		// The transaction that creates the Email is not a try of the send.
		return fn(ctx)
	}
	f.options = usecase.NewStepOptions(opts...)
	for {
		f.tries++
		out, err := fn(ctx)
		temporary := errors.Is(err, apperr.ErrUnavailable) || errors.Is(err, apperr.ErrDeadlineExceeded)
		if !temporary || f.tries == f.options.MaxTries {
			return out, err
		}
	}
}

// Transaction is a step that tries again, as in the workflow runtime.
func (f *retryingFlow) Transaction(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	return f.Step(ctx, name, fn, opts...)
}

func TestUserUseCase_RunReissueEmailVerification(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	user := &entity.User{ID: testResolveUserID, ProviderUserID: testResolveExtID}

	t.Run("sends a fresh code to the User of the request", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.repo.EXPECT().Get(mock.Anything, testResolveUserID).Return(user, nil).Once()
		d.emailVerifier.EXPECT().ResendVerification(mock.Anything, "email-1", user).Return("", nil).Once()

		_, err := d.uc.RunReissueEmailVerification(ctx, &inlineFlow{}, usecase.UserRequest{UserID: testResolveUserID})

		require.NoError(t, err)
	})

	// @spec components/usecase/user/reissue-email-verification "Identity provider down"
	t.Run("tries the step again and sends once the identity provider answers", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.repo.EXPECT().Get(mock.Anything, testResolveUserID).Return(user, nil).Once()
		d.emailVerifier.EXPECT().ResendVerification(mock.Anything, "email-1", user).
			Return("", apperr.New(codes.Unavailable, "identity service unavailable")).Once()
		d.emailVerifier.EXPECT().ResendVerification(mock.Anything, "email-1", user).Return("", nil).Once()
		f := &retryingFlow{}

		_, err := d.uc.RunReissueEmailVerification(ctx, f, usecase.UserRequest{UserID: testResolveUserID})

		require.NoError(t, err)
		assert.Equal(t, 2, f.tries)
	})

	t.Run("ends with a refusal of the identity provider", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.repo.EXPECT().Get(mock.Anything, testResolveUserID).Return(user, nil).Once()
		d.emailVerifier.EXPECT().ResendVerification(mock.Anything, "email-1", user).
			Return("", apperr.New(codes.Internal, "identity provider refused")).Once()

		_, err := d.uc.RunReissueEmailVerification(ctx, &retryingFlow{}, usecase.UserRequest{UserID: testResolveUserID})

		assert.ErrorIs(t, err, apperr.ErrInternal)
	})
}

func TestUserUseCase_RunSendPasskeyRecoveryLink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// @spec components/usecase/user/send-passkey-recovery-link "Fan with a verified address"
	t.Run("sends one registration link to the User of the request", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().Get(mock.Anything, "user-1").Return(passkeyFan, nil).Once()
		d.links.EXPECT().SendPasskeyRegistrationLink(mock.Anything, "email-1", passkeyFan).Return("", nil).Once()

		_, err := d.uc.RunSendPasskeyRecoveryLink(ctx, &inlineFlow{}, usecase.UserRequest{UserID: "user-1"})

		require.NoError(t, err)
	})

	// @spec components/usecase/user/send-passkey-recovery-link "Mail service down"
	t.Run("tries the step again and sends once the mail service answers", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().Get(mock.Anything, "user-1").Return(passkeyFan, nil).Once()
		d.links.EXPECT().SendPasskeyRegistrationLink(mock.Anything, "email-1", passkeyFan).
			Return("", apperr.New(codes.Unavailable, "postmark down")).Once()
		d.links.EXPECT().SendPasskeyRegistrationLink(mock.Anything, "email-1", passkeyFan).Return("", nil).Once()
		f := &retryingFlow{}

		_, err := d.uc.RunSendPasskeyRecoveryLink(ctx, f, usecase.UserRequest{UserID: "user-1"})

		require.NoError(t, err)
		assert.Equal(t, 2, f.tries)
	})

	t.Run("ends with a refusal of the mail service", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().Get(mock.Anything, "user-1").Return(passkeyFan, nil).Once()
		d.links.EXPECT().SendPasskeyRegistrationLink(mock.Anything, "email-1", passkeyFan).
			Return("", apperr.New(codes.Internal, "postmark refused")).Once()

		_, err := d.uc.RunSendPasskeyRecoveryLink(ctx, &retryingFlow{}, usecase.UserRequest{UserID: "user-1"})

		assert.ErrorIs(t, err, apperr.ErrInternal)
	})
}

// A run that started before the patch keeps the steps it recorded and sends
// its email without an Email id.
func TestUserUseCase_AccountRunsBeforeSendThroughEmail(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	user := &entity.User{ID: testResolveUserID, ProviderUserID: testResolveExtID}

	t.Run("reissue-email-verification", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.repo.EXPECT().Get(mock.Anything, testResolveUserID).Return(user, nil).Once()
		d.emailVerifier.EXPECT().ResendVerification(mock.Anything, "", user).Return("", nil).Once()
		flow := newReplayFlow()
		flow.beforePatch = true

		_, err := d.uc.RunReissueEmailVerification(ctx, flow, usecase.UserRequest{UserID: testResolveUserID})

		require.NoError(t, err)
		assert.Contains(t, flow.recorded, "reissue", "the step of the old path")
		assert.NotContains(t, flow.recorded, "create email")
	})

	t.Run("send-passkey-recovery-link", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().Get(mock.Anything, "user-1").Return(passkeyFan, nil).Once()
		d.links.EXPECT().SendPasskeyRegistrationLink(mock.Anything, "", passkeyFan).Return("", nil).Once()
		flow := newReplayFlow()
		flow.beforePatch = true

		_, err := d.uc.RunSendPasskeyRecoveryLink(ctx, flow, usecase.UserRequest{UserID: "user-1"})

		require.NoError(t, err)
		assert.Contains(t, flow.recorded, "send")
		assert.NotContains(t, flow.recorded, "create email")
	})

	t.Run("notify-passkey-change", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		change := entity.PasskeyChange{Kind: entity.PasskeyChangeAdded, ChangeTime: time.Date(2026, 10, 22, 3, 4, 0, 0, time.UTC)}
		d.repo.EXPECT().Get(mock.Anything, "user-1").Return(passkeyFan, nil).Once()
		d.changeEmails.EXPECT().SendPasskeyChangeEmail(mock.Anything, "", passkeyFan, change).Return("", nil).Once()
		flow := newReplayFlow()
		flow.beforePatch = true

		_, err := d.uc.RunNotifyPasskeyChange(ctx, flow, usecase.PasskeyChangeNotice{UserID: "user-1", Change: change})

		require.NoError(t, err)
		assert.Contains(t, flow.recorded, "email")
		assert.NotContains(t, flow.recorded, "create email")
	})
}

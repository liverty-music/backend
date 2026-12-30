package usecase_test

import (
	"context"
	"errors"
	"testing"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/usecase"
)

// retryingFlow runs a step again while it fails with Unavailable or
// DeadlineExceeded, up to the step's limit of tries, as the workflow runtime
// does. It keeps the step's options and counts the tries of each step; tries
// is the largest count of any step.
type retryingFlow struct {
	inlineFlow
	tries   int
	options usecase.StepOptions
}

func (f *retryingFlow) Step(ctx context.Context, _ string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	f.options = usecase.NewStepOptions(opts...)
	for tries := 1; ; tries++ {
		f.tries = max(f.tries, tries)
		out, err := fn(ctx)
		temporary := errors.Is(err, apperr.ErrUnavailable) || errors.Is(err, apperr.ErrDeadlineExceeded)
		if !temporary || tries == f.options.MaxTries {
			return out, err
		}
	}
}

// Transaction is a step that tries again, as in the workflow runtime.
func (f *retryingFlow) Transaction(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	return f.Step(ctx, name, fn, opts...)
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

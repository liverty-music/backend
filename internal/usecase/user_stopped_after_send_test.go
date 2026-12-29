package usecase_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

// stoppedAfterSend builds a UserUseCase whose Email store holds one Email and
// whose mail service has no message for it on the first ask and the message
// the first run sent on the second ask: the state of a worker that stopped
// after the mail service accepted the email.
func stoppedAfterSend(t *testing.T) (*entitymocks.MockEmailVerifier, *entitymocks.MockPasskeyRegistrationLinkSender, *entitymocks.MockUserRepository, usecase.UserUseCase) {
	t.Helper()
	emails := newEmailDeps(t)
	emails.emails.EXPECT().Create(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, kind entity.EmailKind) (*entity.Email, error) {
			return &entity.Email{ID: "email-1", Kind: kind}, nil
		}).Once()
	emails.finder.EXPECT().Find(mock.Anything, "email-1").Return("", false, nil).Once()
	emails.finder.EXPECT().Find(mock.Anything, "email-1").Return("msg-1", true, nil).Once()
	repo := entitymocks.NewMockUserRepository(t)
	repo.EXPECT().Get(mock.Anything, "user-1").Return(passkeyFan, nil).Maybe()
	verifier := entitymocks.NewMockEmailVerifier(t)
	links := entitymocks.NewMockPasskeyRegistrationLinkSender(t)
	uc := usecase.NewUserUseCase(repo, nil, usecase.DeletionBlockerReads{}, ucmocks.NewMockWorkflows(t), verifier, nil, nil,
		usecase.PasskeyMailers{RegistrationLinks: links, Email: emails.uc}, usecase.FollowPlanEnding{}, usecase.EmailChangePorts{}, nil, time.Now, newTestLogger(t))
	return verifier, links, repo, uc
}

func TestUserUseCase_StoppedAfterTheEmailWasSent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	req := usecase.UserRequest{UserID: "user-1"}

	// @spec components/usecase/user/reissue-email-verification "Stopped after the code was sent"
	t.Run("a verification code that was sent is not sent again", func(t *testing.T) {
		t.Parallel()
		verifier, _, _, uc := stoppedAfterSend(t)
		verifier.EXPECT().ResendVerification(mock.Anything, "email-1", passkeyFan).Return("msg-1", nil).Once()
		flow := &stoppingFlow{replayFlow: newReplayFlow(), after: "send email"}

		_, err := uc.RunReissueEmailVerification(ctx, flow, req)
		require.ErrorIs(t, err, errStopped)
		flow.after = ""
		flow.resumed = true
		_, err = uc.RunReissueEmailVerification(ctx, flow, req)

		require.NoError(t, err)
		// The one send expectation above fails the test when a second code
		// is issued: the User has one email, and its link works.
	})

	// @spec components/usecase/user/send-passkey-recovery-link "Stopped after the link was sent"
	t.Run("a recovery link that was sent is not sent again", func(t *testing.T) {
		t.Parallel()
		_, links, _, uc := stoppedAfterSend(t)
		links.EXPECT().SendPasskeyRegistrationLink(mock.Anything, "email-1", passkeyFan).Return("msg-1", nil).Once()
		flow := &stoppingFlow{replayFlow: newReplayFlow(), after: "send email"}

		_, err := uc.RunSendPasskeyRecoveryLink(ctx, flow, req)
		require.ErrorIs(t, err, errStopped)
		flow.after = ""
		flow.resumed = true
		_, err = uc.RunSendPasskeyRecoveryLink(ctx, flow, req)

		require.NoError(t, err)
	})
}

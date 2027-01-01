package usecase_test

import (
	"context"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type userPasskeyTestDeps struct {
	repo         *entitymocks.MockUserRepository
	workflows    *ucmocks.MockWorkflows
	links        *entitymocks.MockPasskeyRegistrationLinkSender
	changeEmails *entitymocks.MockPasskeyChangeEmailSender
	email        *emailDeps
	uc           usecase.UserUseCase
}

// newUserPasskeyTestDeps returns a UserUseCase with strict mocks whose
// background recovery task runs before RequestPasskeyRecovery returns.
func newUserPasskeyTestDeps(t *testing.T) *userPasskeyTestDeps {
	t.Helper()
	d := &userPasskeyTestDeps{
		repo:         entitymocks.NewMockUserRepository(t),
		workflows:    ucmocks.NewMockWorkflows(t),
		links:        entitymocks.NewMockPasskeyRegistrationLinkSender(t),
		changeEmails: entitymocks.NewMockPasskeyChangeEmailSender(t),
		email:        newEmailDeps(t),
	}
	d.email.acceptsAny()
	d.uc = usecase.NewUserUseCase(d.repo, nil, usecase.DeletionBlockerReads{}, d.workflows, nil,
		usecase.PasskeyMailers{RegistrationLinks: d.links, ChangeEmails: d.changeEmails, Email: d.email.uc}, usecase.FollowPlanEnding{}, usecase.EmailChangePorts{}, nil, time.Now, newTestLogger(t))
	usecase.RunPasskeyRecoverySynchronously(d.uc)
	return d
}

var passkeyFan = &entity.User{ID: "user-1", ProviderUserID: "zitadel-fan-1", Email: "fan@example.com", PreferredLanguage: "ja"}

func TestUserUseCase_RequestPasskeyRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// @spec components/usecase/user/request-passkey-recovery "Address of a fan account"
	// @spec components/infrastructure/backend/process/request-time-limits "Work that has to finish"
	t.Run("starts the recovery link with the user id only for a fan's address", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		// The call is answered before this work runs, so it waits for a database
		// connection past the limit of a call, for 30 seconds from its start.
		afterResponse := mock.MatchedBy(func(ctx context.Context) bool { return finishesWithin(ctx, 30*time.Second) })
		d.repo.EXPECT().GetByEmail(afterResponse, "fan@example.com").Return(passkeyFan, nil).Once()
		d.workflows.EXPECT().Start(afterResponse, usecase.WorkflowSendPasskeyRecoveryLink, mock.Anything,
			usecase.UserRequest{UserID: "user-1"}, mock.Anything).Return(nil).Once()

		d.uc.RequestPasskeyRecovery(ctx, "fan@example.com")
	})

	t.Run("each request starts its own run", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().GetByEmail(mock.Anything, "fan@example.com").Return(passkeyFan, nil).Twice()
		var ids []string
		d.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSendPasskeyRecoveryLink, mock.Anything, mock.Anything, mock.Anything).
			RunAndReturn(func(_ context.Context, _, id string, _ any, _ ...usecase.StartOption) error {
				ids = append(ids, id)
				return nil
			}).Twice()

		d.uc.RequestPasskeyRecovery(ctx, "fan@example.com")
		d.uc.RequestPasskeyRecovery(ctx, "fan@example.com")

		require.Len(t, ids, 2)
		assert.NotEqual(t, ids[0], ids[1])
	})

	// @spec components/usecase/user/request-passkey-recovery "Address with no account"
	t.Run("succeeds the same way and starts nothing for an address no user has", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().GetByEmail(mock.Anything, "nobody@example.com").Return(nil, apperr.New(codes.NotFound, "no user")).Once()
		// The strict workflows mock fails the test if anything is started.

		d.uc.RequestPasskeyRecovery(ctx, "nobody@example.com")
	})

	// @spec components/usecase/user/request-passkey-recovery "Store unavailable"
	t.Run("still succeeds and starts nothing when the store is unavailable", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().GetByEmail(mock.Anything, "fan@example.com").Return(nil, apperr.New(codes.Unavailable, "db down")).Once()

		d.uc.RequestPasskeyRecovery(ctx, "fan@example.com")
	})

	// @spec components/usecase/user/request-passkey-recovery "Work cannot be started"
	t.Run("still succeeds when the recovery link cannot be started", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().GetByEmail(mock.Anything, "fan@example.com").Return(passkeyFan, nil).Once()
		d.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSendPasskeyRecoveryLink, mock.Anything, mock.Anything, mock.Anything).
			Return(apperr.New(codes.Unavailable, "database down")).Once()

		d.uc.RequestPasskeyRecovery(ctx, "fan@example.com")
	})

	// @spec components/usecase/user/request-passkey-recovery "Fourth request for one address"
	t.Run("starts at most 3 links per address, comparing it without regard to letter case", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().GetByEmail(mock.Anything, mock.Anything).Return(passkeyFan, nil).Times(3)
		d.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSendPasskeyRecoveryLink, mock.Anything, mock.Anything, mock.Anything).Return(nil).Times(3)

		d.uc.RequestPasskeyRecovery(ctx, "fan@example.com")
		d.uc.RequestPasskeyRecovery(ctx, "Fan@Example.com")
		d.uc.RequestPasskeyRecovery(ctx, "fan@example.com")
		// The fourth request within the window returns without a lookup or
		// a start (the mocks allow exactly three of each).
		d.uc.RequestPasskeyRecovery(ctx, "FAN@example.com")

		// Another address has its own allowance.
		d.repo.EXPECT().GetByEmail(mock.Anything, "other@example.com").Return(nil, apperr.ErrNotFound).Once()
		d.uc.RequestPasskeyRecovery(ctx, "other@example.com")
	})

	t.Run("answers before the lookup and the start run, on a context the request's cancel does not stop", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		var tasks []func()
		usecase.RunPasskeyRecoveryWith(d.uc, func(task func()) { tasks = append(tasks, task) })
		reqCtx, cancel := context.WithCancel(ctx)

		// No repository or workflows call happens before it returns.
		d.uc.RequestPasskeyRecovery(reqCtx, "fan@example.com")
		cancel()

		require.Len(t, tasks, 1)
		d.repo.EXPECT().GetByEmail(mock.Anything, "fan@example.com").
			RunAndReturn(func(ctx context.Context, _ string) (*entity.User, error) {
				assert.NoError(t, ctx.Err(), "the background lookup outlives the request")
				return passkeyFan, nil
			}).Once()
		d.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSendPasskeyRecoveryLink, mock.Anything, mock.Anything, mock.Anything).Return(nil).Once()
		tasks[0]()
	})
}

func TestUserUseCase_SendPasskeyRecoveryLinkEmail(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("sends the registration link to the user", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().Get(mock.Anything, "user-1").Return(passkeyFan, nil).Once()
		d.links.EXPECT().SendPasskeyRegistrationLink(mock.Anything, "email-1", passkeyFan).Return("", nil).Once()

		assert.NoError(t, runRecoveryLink(ctx, d.uc))
	})

	// @spec components/usecase/user/send-passkey-recovery-link "Unverified address"
	t.Run("finishes without failing when the User's email is not verified", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().Get(mock.Anything, "user-1").Return(passkeyFan, nil).Once()
		d.links.EXPECT().SendPasskeyRegistrationLink(mock.Anything, "email-1", passkeyFan).
			Return("", apperr.New(codes.FailedPrecondition, "not verified")).Once()

		assert.NoError(t, runRecoveryLink(ctx, d.uc))
	})

	t.Run("finishes without failing when the identity no longer exists", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().Get(mock.Anything, "user-1").Return(passkeyFan, nil).Once()
		d.links.EXPECT().SendPasskeyRegistrationLink(mock.Anything, "email-1", passkeyFan).
			Return("", apperr.New(codes.NotFound, "identity gone")).Once()

		assert.NoError(t, runRecoveryLink(ctx, d.uc))
	})

	// @spec components/usecase/user/send-passkey-recovery-link "Account deleted since the request"
	t.Run("finishes without sending when the user no longer exists", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().Get(mock.Anything, "user-1").Return(nil, apperr.New(codes.NotFound, "no user")).Once()
		// The strict link sender mock fails the test if anything is sent.

		assert.NoError(t, runRecoveryLink(ctx, d.uc))
	})

	// @spec components/usecase/user/send-passkey-recovery-link "Mail service refuses"
	t.Run("fails with the mail service's refusal", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().Get(mock.Anything, "user-1").Return(passkeyFan, nil).Once()
		d.links.EXPECT().SendPasskeyRegistrationLink(mock.Anything, "email-1", passkeyFan).
			Return("", apperr.New(codes.Internal, "postmark down")).Once()

		err := runRecoveryLink(ctx, d.uc)

		assert.ErrorIs(t, err, apperr.ErrInternal)
	})

	t.Run("fails so it runs again when the user cannot be read", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().Get(mock.Anything, "user-1").Return(nil, apperr.New(codes.Unavailable, "db down")).Once()

		assert.ErrorIs(t, runRecoveryLink(ctx, d.uc), apperr.ErrUnavailable)
	})
}

func TestUserUseCase_NotifyPasskeyChangeEmail(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	changeTime := time.Date(2026, 10, 22, 3, 4, 0, 0, time.UTC)

	// @spec components/usecase/user/notify-passkey-change "Passkey added on a new device"
	t.Run("emails the fan that the named passkey was added", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		change := entity.PasskeyChange{Kind: entity.PasskeyChangeAdded, Name: "Google Pixel 9, Android, Chrome", ChangeTime: changeTime}
		d.repo.EXPECT().Get(mock.Anything, "user-1").Return(passkeyFan, nil).Once()
		d.changeEmails.EXPECT().SendPasskeyChangeEmail(mock.Anything, "email-1", passkeyFan, change).Return("", nil).Once()

		assert.NoError(t, runPasskeyNotice(ctx, d.uc, "user-1", change))
	})

	// @spec components/usecase/user/notify-passkey-change "Passkey added through a recovery link"
	t.Run("emails the same added email for a passkey registered with a recovery link", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		// A recovery-link registration is recorded and announced as the same
		// added Passkey, named by the device it was made on.
		change := entity.PasskeyChange{Kind: entity.PasskeyChangeAdded, Name: "Apple iPhone, iOS, Mobile Safari", ChangeTime: changeTime}
		d.repo.EXPECT().Get(mock.Anything, "user-1").Return(passkeyFan, nil).Once()
		d.changeEmails.EXPECT().SendPasskeyChangeEmail(mock.Anything, "email-1", passkeyFan, change).Return("", nil).Once()

		assert.NoError(t, runPasskeyNotice(ctx, d.uc, "user-1", change))
	})

	// @spec components/usecase/user/notify-passkey-change "Passkey removed"
	t.Run("emails the fan that a passkey was removed", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		change := entity.PasskeyChange{Kind: entity.PasskeyChangeRemoved, ChangeTime: changeTime}
		d.repo.EXPECT().Get(mock.Anything, "user-1").Return(passkeyFan, nil).Once()
		d.changeEmails.EXPECT().SendPasskeyChangeEmail(mock.Anything, "email-1", passkeyFan, change).Return("", nil).Once()

		assert.NoError(t, runPasskeyNotice(ctx, d.uc, "user-1", change))
	})

	// @spec components/usecase/user/notify-passkey-change "Identity with no account"
	t.Run("finishes without sending when the user no longer exists", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().Get(mock.Anything, "user-gone").Return(nil, apperr.New(codes.NotFound, "no user")).Once()
		// The strict change email mock fails the test if anything is sent.

		assert.NoError(t, runPasskeyNotice(ctx, d.uc, "user-gone", entity.PasskeyChange{Kind: entity.PasskeyChangeAdded, ChangeTime: changeTime}))
	})

	// @spec components/usecase/user/notify-passkey-change "Mail unavailable"
	t.Run("fails with Unavailable so it runs again, and sends when it runs again", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		change := entity.PasskeyChange{Kind: entity.PasskeyChangeRemoved, ChangeTime: changeTime}
		d.repo.EXPECT().Get(mock.Anything, "user-1").Return(passkeyFan, nil).Twice()
		d.changeEmails.EXPECT().SendPasskeyChangeEmail(mock.Anything, "email-1", passkeyFan, change).
			Return("", apperr.New(codes.Unavailable, "postmark down")).Once()
		d.changeEmails.EXPECT().SendPasskeyChangeEmail(mock.Anything, "email-1", passkeyFan, change).Return("", nil).Once()

		assert.ErrorIs(t, runPasskeyNotice(ctx, d.uc, "user-1", change), apperr.ErrUnavailable)
		assert.NoError(t, runPasskeyNotice(ctx, d.uc, "user-1", change))
	})

	t.Run("fails with InvalidArgument for an unknown kind of change", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)

		err := runPasskeyNotice(ctx, d.uc, "user-1", entity.PasskeyChange{Kind: "renamed", ChangeTime: changeTime})

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})
}

// runRecoveryLink runs the send-passkey-recovery-link workflow for user-1.
func runRecoveryLink(ctx context.Context, uc usecase.UserUseCase) error {
	_, err := uc.RunSendPasskeyRecoveryLink(ctx, &inlineFlow{}, usecase.UserRequest{UserID: "user-1"})
	return err
}

// runPasskeyNotice runs the notify-passkey-change workflow.
func runPasskeyNotice(ctx context.Context, uc usecase.UserUseCase, userID string, change entity.PasskeyChange) error {
	_, err := uc.RunNotifyPasskeyChange(ctx, &inlineFlow{}, usecase.PasskeyChangeNotice{UserID: userID, Change: change})
	return err
}

func TestUserUseCase_RunNotifyPasskeyChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	change := entity.PasskeyChange{Kind: entity.PasskeyChangeAdded, ChangeTime: time.Date(2026, 10, 22, 3, 4, 0, 0, time.UTC)}

	// @spec components/usecase/user/notify-passkey-change "Passkey registered at sign-up"
	t.Run("emails the added Passkey of the User it was recorded for", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().Get(mock.Anything, "user-1").Return(passkeyFan, nil).Once()
		d.changeEmails.EXPECT().SendPasskeyChangeEmail(mock.Anything, "email-1", passkeyFan, change).Return("", nil).Once()

		_, err := d.uc.RunNotifyPasskeyChange(ctx, &inlineFlow{}, usecase.PasskeyChangeNotice{UserID: "user-1", Change: change})

		assert.NoError(t, err)
	})

	// @spec components/usecase/user/notify-passkey-change "Delivered twice"
	t.Run("the same announcement starts one email", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		notice := usecase.PasskeyChangeNotice{UserID: "user-1", Change: change}
		// The runtime runs one workflow per id: a start under an id it has
		// seen runs nothing.
		started := map[string]bool{}
		d.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowNotifyPasskeyChange, mock.Anything, notice, mock.Anything).
			RunAndReturn(func(ctx context.Context, _, id string, input any, _ ...usecase.StartOption) error {
				if started[id] {
					return nil
				}
				started[id] = true
				_, err := d.uc.RunNotifyPasskeyChange(ctx, &inlineFlow{}, input.(usecase.PasskeyChangeNotice))
				return err
			}).Twice()
		d.repo.EXPECT().Get(mock.Anything, "user-1").Return(passkeyFan, nil).Once()
		d.changeEmails.EXPECT().SendPasskeyChangeEmail(mock.Anything, "email-1", passkeyFan, change).Return("", nil).Once()

		require.NoError(t, d.uc.StartNotifyPasskeyChange(ctx, "announcement-1", notice))
		require.NoError(t, d.uc.StartNotifyPasskeyChange(ctx, "announcement-1", notice))
	})
}

func TestUserUseCase_RecordLogin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	at := time.Date(2026, 10, 28, 12, 0, 0, 0, time.FixedZone("JST", 9*60*60))

	// @spec components/usecase/user/record-login "Fan signs in"
	t.Run("records the sign-in for the identity's User", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().GetByProviderUserID(mock.Anything, "zitadel-fan-1").Return(passkeyFan, nil).Once()
		d.repo.EXPECT().RecordLogin(mock.Anything, "user-1", at).Return(nil).Once()

		assert.NoError(t, d.uc.RecordLogin(ctx, "zitadel-fan-1", at))
	})

	// @spec components/usecase/user/record-login "Identity with no account"
	t.Run("succeeds and records nothing for an identity with no User", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().GetByProviderUserID(mock.Anything, "zitadel-signup-1").Return(nil, apperr.New(codes.NotFound, "no user")).Once()

		assert.NoError(t, d.uc.RecordLogin(ctx, "zitadel-signup-1", at))
	})

	t.Run("succeeds and records nothing for a User deleted after it was read", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().GetByProviderUserID(mock.Anything, "zitadel-fan-1").Return(passkeyFan, nil).Once()
		d.repo.EXPECT().RecordLogin(mock.Anything, "user-1", at).Return(apperr.New(codes.NotFound, "deleted")).Once()

		assert.NoError(t, d.uc.RecordLogin(ctx, "zitadel-fan-1", at))
	})

	// @spec components/usecase/user/record-login "Store unavailable"
	t.Run("fails with Unavailable when the store is unavailable", func(t *testing.T) {
		t.Parallel()
		d := newUserPasskeyTestDeps(t)
		d.repo.EXPECT().GetByProviderUserID(mock.Anything, "zitadel-fan-1").Return(passkeyFan, nil).Once()
		d.repo.EXPECT().RecordLogin(mock.Anything, "user-1", at).Return(apperr.New(codes.Unavailable, "database down")).Once()

		assert.ErrorIs(t, d.uc.RecordLogin(ctx, "zitadel-fan-1", at), apperr.ErrUnavailable)
	})
}

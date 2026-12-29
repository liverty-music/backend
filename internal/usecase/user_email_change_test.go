package usecase_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

type emailChangeDeps struct {
	users      *entitymocks.MockUserRepository
	notices    *entitymocks.MockEmailChangeNoticeSender
	identities *entitymocks.MockIdentityEmailSetter
	plans      *entitymocks.MockFollowPlanRepository
	customers  *entitymocks.MockFollowPlanSubscriptions
	emails     *emailDeps
	workflows  *ucmocks.MockWorkflows
	uc         usecase.UserUseCase
}

func newEmailChangeDeps(t *testing.T) *emailChangeDeps {
	t.Helper()
	d := &emailChangeDeps{
		users:      entitymocks.NewMockUserRepository(t),
		notices:    entitymocks.NewMockEmailChangeNoticeSender(t),
		identities: entitymocks.NewMockIdentityEmailSetter(t),
		plans:      entitymocks.NewMockFollowPlanRepository(t),
		customers:  entitymocks.NewMockFollowPlanSubscriptions(t),
		emails:     newEmailDeps(t),
		workflows:  ucmocks.NewMockWorkflows(t),
	}
	d.uc = usecase.NewUserUseCase(d.users, nil, usecase.DeletionBlockerReads{}, d.workflows, nil, nil, nil,
		usecase.PasskeyMailers{Email: d.emails.uc}, usecase.FollowPlanEnding{},
		usecase.EmailChangePorts{Notices: d.notices, Identities: d.identities, Plans: d.plans, Customers: d.customers},
		runsAnyLock(t), time.Now, newTestLogger(t))
	return d
}

// user is user-1 with the current email.
func (d *emailChangeDeps) user(email string) *entity.User {
	u := &entity.User{ID: "user-1", ProviderUserID: "identity-1", Email: email, EmailVerified: true}
	d.users.EXPECT().Get(mock.Anything, "user-1").Return(u, nil)
	return u
}

func (d *emailChangeDeps) gone() {
	d.users.EXPECT().Get(mock.Anything, "user-1").Return(nil, apperr.New(codes.NotFound, "no user"))
}

// paid gives user-1 a FollowPlan with a provider customer record.
func (d *emailChangeDeps) paid() {
	d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").
		Return(&entity.FollowPlan{UserID: "user-1", ProviderCustomerID: new("cus_1")}, nil)
}

func TestUserUseCase_RunNotifyEmailChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	at := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)

	for name, tc := range map[string]struct {
		change entity.EmailChange
		kind   entity.EmailKind
	}{
		// The notice has a workflow and an Email of its own, so it is sent
		// whatever happens to the email with the code.
		// @spec components/usecase/user/notify-email-change "Code cannot be sent"
		"requested": {entity.EmailChangeRequested, entity.EmailKindEmailChangeRequested},
		// @spec components/usecase/user/notify-email-change "Verified previous email"
		"done": {entity.EmailChangeDone, entity.EmailKindEmailChangeDone},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newEmailChangeDeps(t)
			u := d.user("new@example.com")
			d.emails.creates(tc.kind, "email-1")
			d.emails.notFound("email-1")
			d.notices.EXPECT().SendEmailChangeNotice(mock.Anything, "email-1", u, "fan@example.com", tc.change, at).
				Return("msg-1", nil).Once()

			_, err := d.uc.RunNotifyEmailChange(ctx, &inlineFlow{},
				usecase.EmailChangeNotice{UserID: "user-1", OldEmail: "fan@example.com", Change: tc.change, ChangeTime: at})

			assert.NoError(t, err)
		})
	}

	t.Run("account deleted since", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/user/notify-email-change "Account deleted since"
		d := newEmailChangeDeps(t)
		d.gone()

		_, err := d.uc.RunNotifyEmailChange(ctx, &inlineFlow{},
			usecase.EmailChangeNotice{UserID: "user-1", OldEmail: "fan@example.com", Change: entity.EmailChangeDone, ChangeTime: at})

		assert.NoError(t, err, "nothing is sent")
	})
}

func TestUserUseCase_RunApplyEmailChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := usecase.UserRequest{UserID: "user-1"}

	t.Run("fan on a paid plan", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/user/apply-email-change "Fan on a paid plan"
		d := newEmailChangeDeps(t)
		d.user("new@example.com")
		d.paid()
		d.identities.EXPECT().SetIdentityEmail(mock.Anything, "identity-1", "new@example.com").Return(nil).Once()
		d.customers.EXPECT().SetCustomerEmail(mock.Anything, "cus_1", "new@example.com").Return(nil).Once()

		_, err := d.uc.RunApplyEmailChange(ctx, &inlineFlow{}, in)

		assert.NoError(t, err)
	})

	for name, plan := range map[string]*entity.FollowPlan{
		"no follow plan": nil,
		"a follow plan without a customer record": {UserID: "user-1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// @spec components/usecase/user/apply-email-change "Fan who never paid"
			d := newEmailChangeDeps(t)
			d.user("new@example.com")
			if plan == nil {
				d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(nil, apperr.New(codes.NotFound, "none"))
			} else {
				d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(plan, nil)
			}
			d.identities.EXPECT().SetIdentityEmail(mock.Anything, "identity-1", "new@example.com").Return(nil).Once()

			_, err := d.uc.RunApplyEmailChange(ctx, &inlineFlow{}, in)

			assert.NoError(t, err)
		})
	}

	t.Run("two changes in a row", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/user/apply-email-change "Two changes in a row"
		d := newEmailChangeDeps(t)
		d.user("c@example.com")
		d.paid()
		d.identities.EXPECT().SetIdentityEmail(mock.Anything, "identity-1", "c@example.com").Return(nil).Twice()
		d.customers.EXPECT().SetCustomerEmail(mock.Anything, "cus_1", "c@example.com").Return(nil).Twice()

		for range 2 {
			_, err := d.uc.RunApplyEmailChange(ctx, &inlineFlow{}, in)
			require.NoError(t, err)
		}
	})

	t.Run("identity provider down", func(t *testing.T) {
		t.Parallel()
		// The step fails with Unavailable, which the engine tries again until
		// the workflow's deadline of 24 hours.
		// @spec components/usecase/user/apply-email-change "Identity provider down"
		d := newEmailChangeDeps(t)
		d.user("new@example.com")
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(nil, apperr.New(codes.NotFound, "none"))
		d.identities.EXPECT().SetIdentityEmail(mock.Anything, "identity-1", "new@example.com").
			Return(apperr.New(codes.Unavailable, "identity provider")).Once()
		d.identities.EXPECT().SetIdentityEmail(mock.Anything, "identity-1", "new@example.com").Return(nil).Once()
		flow := newReplayFlow()

		_, err := d.uc.RunApplyEmailChange(ctx, flow, in)
		require.ErrorIs(t, err, apperr.ErrUnavailable)
		_, err = d.uc.RunApplyEmailChange(ctx, flow, in)

		assert.NoError(t, err)
	})

	t.Run("payment provider does not answer", func(t *testing.T) {
		t.Parallel()
		// @spec components/infrastructure/backend/process/database-decisions "Payment provider does not answer about an email address"
		synctest.Test(t, func(t *testing.T) {
			d := newEmailChangeDeps(t)
			d.user("new@example.com")
			d.paid()
			d.identities.EXPECT().SetIdentityEmail(mock.Anything, "identity-1", "new@example.com").Return(nil).Once()
			// The first call is never answered. It has a limit of its own: the
			// workflow's is 24 hours.
			d.customers.EXPECT().SetCustomerEmail(mock.Anything, "cus_1", "new@example.com").
				RunAndReturn(func(ctx context.Context, _, _ string) error {
					select {
					case <-ctx.Done():
						return apperr.Wrap(ctx.Err(), codes.Unavailable, "payment provider")
					case <-time.After(24 * time.Hour):
						return apperr.New(codes.Internal, "the call has no limit")
					}
				}).Once()
			d.customers.EXPECT().SetCustomerEmail(mock.Anything, "cus_1", "new@example.com").Return(nil).Once()
			flow := newReplayFlow()
			start := time.Now()

			_, err := d.uc.RunApplyEmailChange(t.Context(), flow, in)

			// The step ends, and the User's lock with it, with an error the
			// engine tries again.
			require.ErrorIs(t, err, apperr.ErrUnavailable)
			assert.Equal(t, 30*time.Second, time.Since(start))
			_, err = d.uc.RunApplyEmailChange(t.Context(), flow, in)
			assert.NoError(t, err)
		})
	})

	t.Run("account deleted since", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/user/apply-email-change "Account deleted since"
		d := newEmailChangeDeps(t)
		d.gone()

		_, err := d.uc.RunApplyEmailChange(ctx, &inlineFlow{}, in)

		assert.NoError(t, err)
	})

	t.Run("identity gone", func(t *testing.T) {
		t.Parallel()
		d := newEmailChangeDeps(t)
		d.user("new@example.com")
		d.identities.EXPECT().SetIdentityEmail(mock.Anything, "identity-1", "new@example.com").
			Return(apperr.New(codes.NotFound, "no identity")).Once()

		_, err := d.uc.RunApplyEmailChange(ctx, &inlineFlow{}, in)

		assert.NoError(t, err)
	})

	t.Run("sign-in name taken", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/user/apply-email-change "Identity without a User holds the name"
		d := newEmailChangeDeps(t)
		d.user("new@example.com")
		d.paid()
		d.identities.EXPECT().SetIdentityEmail(mock.Anything, "identity-1", "new@example.com").
			Return(apperr.New(codes.AlreadyExists, "taken")).Once()
		d.customers.EXPECT().SetCustomerEmail(mock.Anything, "cus_1", "new@example.com").Return(nil).Once()

		_, err := d.uc.RunApplyEmailChange(ctx, &inlineFlow{}, in)

		assert.ErrorIs(t, err, apperr.ErrAlreadyExists, "reported for an admin")
	})

	t.Run("customer record missing at the payment provider", func(t *testing.T) {
		t.Parallel()
		d := newEmailChangeDeps(t)
		d.user("new@example.com")
		d.paid()
		d.identities.EXPECT().SetIdentityEmail(mock.Anything, "identity-1", "new@example.com").Return(nil).Once()
		d.customers.EXPECT().SetCustomerEmail(mock.Anything, "cus_1", "new@example.com").
			Return(apperr.New(codes.NotFound, "no such customer")).Once()

		_, err := d.uc.RunApplyEmailChange(ctx, &inlineFlow{}, in)

		assert.ErrorIs(t, err, apperr.ErrNotFound, "reported for an admin")
	})
}

func TestUserUseCase_StartEmailChangeWorkflows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("runs of one user do not overlap", func(t *testing.T) {
		t.Parallel()
		d := newEmailChangeDeps(t)
		starts := captureStarts(d.workflows)

		require.NoError(t, d.uc.StartApplyEmailChange(ctx, "announcement-1", "user-1"))

		got := starts()
		require.Len(t, got, 1)
		assert.Equal(t, usecase.WorkflowApplyEmailChange, got[0].workflow)
		assert.Equal(t, "apply-email-change:announcement-1", got[0].id)
	})

	t.Run("a notice delivered twice is one workflow", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/user/notify-email-change "Delivered twice"
		d := newEmailChangeDeps(t)
		starts := captureStarts(d.workflows)
		notice := usecase.EmailChangeNotice{UserID: "user-1", OldEmail: "fan@example.com", Change: entity.EmailChangeDone}

		require.NoError(t, d.uc.StartNotifyEmailChange(ctx, "announcement-1", notice))
		require.NoError(t, d.uc.StartNotifyEmailChange(ctx, "announcement-1", notice))

		// Both starts carry one id, so the workflow runtime runs one workflow.
		got := starts()
		require.Len(t, got, 2)
		assert.Equal(t, got[0].id, got[1].id)
	})
}

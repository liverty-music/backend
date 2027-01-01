package usecase_test

import (
	"context"
	"fmt"
	"testing"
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

var verificationKey = entity.EmailVerificationCodeKey("0123456789abcdef0123456789abcdef")

type verificationDeps struct {
	users         *entitymocks.MockUserRepository
	verifications *entitymocks.MockEmailVerificationRepository
	mailer        *entitymocks.MockEmailVerificationMailer
	emails        *emailDeps
	// starts are the workflows Create started.
	starts []startCall
	now    time.Time
	uc     usecase.EmailVerificationUseCase
}

func newVerificationDeps(t *testing.T) *verificationDeps {
	t.Helper()
	d := &verificationDeps{
		users:         entitymocks.NewMockUserRepository(t),
		verifications: entitymocks.NewMockEmailVerificationRepository(t),
		mailer:        entitymocks.NewMockEmailVerificationMailer(t),
		emails:        newEmailDeps(t),
		now:           time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC),
	}
	workflows := ucmocks.NewMockWorkflows(t)
	// A run with no option and one with an option.
	record := func(workflow, id string, input any, opts []usecase.StartOption) error {
		d.starts = append(d.starts, startCall{workflow: workflow, id: id, input: input, options: usecase.NewStartOptions(opts...)})
		return nil
	}
	workflows.EXPECT().Start(mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, workflow, id string, input any, opts ...usecase.StartOption) error {
			return record(workflow, id, input, opts)
		}).Maybe()
	d.uc = usecase.NewEmailVerificationUseCase(d.users, d.verifications, verificationKey, d.mailer, d.emails.uc,
		workflows, runsAnyLock(t), func() time.Time { return d.now }, usecase.EmailVerificationLimits{PerUser: 3, PerUserDay: 10, PerAddress: 3}, newTestLogger(t))
	return d
}

// verification is the EmailVerification of user-1 for email, asked for age ago.
func (d *verificationDeps) verification(email string, age time.Duration) *entity.EmailVerification {
	return &entity.EmailVerification{ID: "ev-1", UserID: "user-1", Email: email, CreateTime: d.now.Add(-age)}
}

// user is user-1 with the email fan@example.com.
func (d *verificationDeps) user(verified bool) *entity.User {
	u := &entity.User{ID: "user-1", Email: "fan@example.com", EmailVerified: verified, PreferredLanguage: "en"}
	d.users.EXPECT().Get(mock.Anything, "user-1").Return(u, nil)
	return u
}

// stores expects Create for email and returns the stored EmailVerification.
func (d *verificationDeps) stores(email string) *entity.EmailVerification {
	v := &entity.EmailVerification{ID: "ev-new", UserID: "user-1", Email: email, CreateTime: d.now}
	d.verifications.EXPECT().Create(mock.Anything, "user-1", email).Return(v, nil).Once()
	return v
}

func (d *verificationDeps) inProgress(v *entity.EmailVerification) {
	if v == nil {
		d.verifications.EXPECT().GetByUserID(mock.Anything, "user-1").Return(nil, apperr.New(codes.NotFound, "none")).Once()
		return
	}
	d.verifications.EXPECT().GetByUserID(mock.Anything, "user-1").Return(v, nil).Once()
}

func (d *verificationDeps) startedWorkflows() []string {
	var names []string
	for _, s := range d.starts {
		names = append(names, s.workflow)
	}
	return names
}

func TestEmailVerificationUseCase_Create(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	send, notify := usecase.WorkflowSendEmailVerification, usecase.WorkflowNotifyEmailChange

	t.Run("own email", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email-verification/create "Own email"
		// @spec components/usecase/email-verification/send "Mail service down for an hour"
		// @spec components/usecase/email/send "Email of an EmailVerification"
		// @spec components/infrastructure/backend/process/durable-workflows "Email of an EmailVerification"
		d := newVerificationDeps(t)
		d.user(false)
		d.inProgress(nil)
		want := d.stores("fan@example.com")

		v, err := d.uc.Create(ctx, "user-1", nil)

		require.NoError(t, err)
		assert.Equal(t, want, v)
		assert.Equal(t, []string{send}, d.startedWorkflows())
		assert.Equal(t, usecase.EmailVerificationSend{EmailVerificationID: "ev-new"}, d.starts[0].input)
		assert.Equal(t, d.now.Add(time.Hour), d.starts[0].options.Deadline, "no try after the code stopped working")
	})

	t.Run("new address of an unverified user", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email-verification/create "New address"
		// @spec components/usecase/email-verification/create "Mistyped address corrected"
		d := newVerificationDeps(t)
		d.user(false)
		d.inProgress(nil)
		d.stores("new@example.com")

		_, err := d.uc.Create(ctx, "user-1", new("new@example.com"))

		require.NoError(t, err)
		assert.Equal(t, []string{send}, d.startedWorkflows(), "no notice to an address never verified")
	})

	t.Run("new address of a verified user", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email-verification/create "Verified old address"
		// @spec components/usecase/email-verification/create "Another code"
		// @spec components/infrastructure/backend/process/identity-provider-credentials "Fan requests a verification resend"
		// @spec components/usecase/email-verification/create "Another code for a new address"
		d := newVerificationDeps(t)
		d.user(true)
		d.inProgress(nil)
		first := d.stores("new@example.com")

		_, err := d.uc.Create(ctx, "user-1", new("new@example.com"))

		require.NoError(t, err)
		require.Equal(t, []string{send, notify}, d.startedWorkflows())
		assert.Equal(t, usecase.EmailChangeNotice{
			UserID: "user-1", OldEmail: "fan@example.com", Change: entity.EmailChangeRequested, ChangeTime: d.now,
		}, d.starts[1].input)

		// Its code stopped working; the fan asks for another one.
		d.now = d.now.Add(2 * time.Hour)
		d.inProgress(first)
		d.stores("new@example.com")

		_, err = d.uc.Create(ctx, "user-1", nil)

		require.NoError(t, err)
		assert.Equal(t, []string{send, notify, send}, d.startedWorkflows(), "no second notice")
	})

	t.Run("already verified", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email-verification/create "Already verified"
		d := newVerificationDeps(t)
		d.user(true)
		d.inProgress(nil)

		_, err := d.uc.Create(ctx, "user-1", nil)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Empty(t, d.startedWorkflows())
	})

	t.Run("taken address", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email-verification/create "Taken address"
		d := newVerificationDeps(t)
		d.user(false)
		d.inProgress(nil)
		d.stores("taken@example.com")

		_, err := d.uc.Create(ctx, "user-1", new("taken@example.com"))

		assert.NoError(t, err, "no lookup of who has the address")
	})

	t.Run("fourth call", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email-verification/create "Fourth call"
		d := newVerificationDeps(t)
		d.user(false)
		d.verifications.EXPECT().GetByUserID(mock.Anything, "user-1").Return(nil, apperr.New(codes.NotFound, "none")).Times(3)
		d.verifications.EXPECT().Create(mock.Anything, "user-1", "fan@example.com").
			Return(d.verification("fan@example.com", 0), nil).Times(3)
		for range 3 {
			_, err := d.uc.Create(ctx, "user-1", nil)
			require.NoError(t, err)
		}

		_, err := d.uc.Create(ctx, "user-1", nil)

		assert.ErrorIs(t, err, apperr.ErrResourceExhausted)
		assert.Len(t, d.startedWorkflows(), 3, "nothing more stored or started")

		// The refused call did not count. The first address has had its three
		// emails of the hour, so this one names another.
		d.now = d.now.Add(10*time.Minute + time.Second)
		d.inProgress(nil)
		d.stores("other@example.com")
		_, err = d.uc.Create(ctx, "user-1", new("other@example.com"))
		assert.NoError(t, err)
	})

	t.Run("work cannot be started", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email-verification/create "Work cannot be started"
		d := newVerificationDeps(t)
		d.user(false)
		d.inProgress(nil)
		d.stores("fan@example.com")
		workflows := ucmocks.NewMockWorkflows(t)
		workflows.EXPECT().Start(mock.Anything, send, mock.Anything, mock.Anything, mock.Anything).
			Return(apperr.New(codes.Unavailable, "store unreachable"))
		// The lock's transaction is rolled back with the failure, so the
		// earlier EmailVerification stays.
		transactor := ucmocks.NewMockTransactor(t)
		var rolledBack error
		transactor.EXPECT().LockUser(mock.Anything, entity.UserID("user-1"), mock.Anything).RunAndReturn(
			func(ctx context.Context, _ entity.UserID, fn func(context.Context) error) error {
				rolledBack = fn(ctx)
				return rolledBack
			})
		uc := usecase.NewEmailVerificationUseCase(d.users, d.verifications, verificationKey, nil, nil,
			workflows, transactor, func() time.Time { return d.now }, usecase.EmailVerificationLimits{PerUser: 3, PerUserDay: 10, PerAddress: 3}, newTestLogger(t))

		_, err := uc.Create(ctx, "user-1", nil)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.Error(t, rolledBack)
	})
}

func TestEmailVerificationUseCase_Get(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for name, tc := range map[string]struct {
		age      time.Duration
		attempts int
		found    bool
	}{
		// @spec components/usecase/email-verification/get "Code sent 10 minutes ago"
		"usable after a wrong code": {10 * time.Minute, 1, true},
		// @spec components/usecase/email-verification/get "Expired"
		"one hour old": {time.Hour, 0, false},
		// @spec components/usecase/email-verification/get "Attempts used up"
		"five codes tried": {time.Minute, 5, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newVerificationDeps(t)
			v := d.verification("fan@example.com", tc.age)
			v.Attempts = tc.attempts
			d.inProgress(v)

			got, err := d.uc.Get(ctx, "user-1")

			if !tc.found {
				assert.ErrorIs(t, err, apperr.ErrNotFound)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, v, got)
		})
	}
}

func TestEmailVerificationUseCase_Confirm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	counted := func(d *verificationDeps, age time.Duration) *entity.EmailVerification {
		v := d.verification("fan@example.com", age)
		v.Attempts = 1
		d.verifications.EXPECT().CountAttempt(mock.Anything, "user-1").Return(v, nil).Once()
		return v
	}

	t.Run("right code", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email-verification/confirm "Right code"
		d := newVerificationDeps(t)
		v := counted(d, 10*time.Minute)
		want := &entity.User{ID: "user-1", Email: "fan@example.com", EmailVerified: true}
		d.verifications.EXPECT().Confirm(mock.Anything, "ev-1").Return(want, nil)

		user, err := d.uc.Confirm(ctx, "user-1", v.Code(verificationKey))

		require.NoError(t, err)
		assert.Equal(t, want, user)
	})

	t.Run("wrong code", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email-verification/confirm "Wrong code"
		// @spec components/usecase/email-verification/confirm "Code of another User"
		d := newVerificationDeps(t)
		v := counted(d, time.Minute)
		// Another User's code: the one of another EmailVerification.
		other := &entity.EmailVerification{ID: "ev-of-another-user"}
		require.NotEqual(t, v.Code(verificationKey), other.Code(verificationKey))

		_, err := d.uc.Confirm(ctx, "user-1", other.Code(verificationKey))

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	t.Run("older than one hour", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email-verification/confirm "Older than 1 hour"
		d := newVerificationDeps(t)
		v := counted(d, 61*time.Minute)

		_, err := d.uc.Confirm(ctx, "user-1", v.Code(verificationKey))

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	for name, tc := range map[string]struct {
		count, want error
	}{
		// @spec components/usecase/email-verification/confirm "Nothing in progress"
		"nothing in progress": {apperr.New(codes.NotFound, "none"), apperr.ErrFailedPrecondition},
		// @spec components/usecase/email-verification/confirm "Sixth attempt with the right code"
		"sixth attempt": {apperr.New(codes.ResourceExhausted, "used up"), apperr.ErrResourceExhausted},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newVerificationDeps(t)
			d.verifications.EXPECT().CountAttempt(mock.Anything, "user-1").Return(nil, tc.count)

			_, err := d.uc.Confirm(ctx, "user-1", d.verification("fan@example.com", 0).Code(verificationKey))

			assert.ErrorIs(t, err, tc.want)
		})
	}

	for name, tc := range map[string]struct {
		confirm, want error
	}{
		// @spec components/usecase/email-verification/confirm "Address taken meanwhile"
		"address taken meanwhile": {apperr.New(codes.AlreadyExists, "taken"), apperr.ErrAlreadyExists},
		"replaced since counted":  {apperr.New(codes.NotFound, "gone"), apperr.ErrFailedPrecondition},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newVerificationDeps(t)
			v := counted(d, time.Minute)
			d.verifications.EXPECT().Confirm(mock.Anything, "ev-1").Return(nil, tc.confirm)

			_, err := d.uc.Confirm(ctx, "user-1", v.Code(verificationKey))

			assert.ErrorIs(t, err, tc.want)
		})
	}
}

func TestEmailVerificationUseCase_RunSend(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := usecase.EmailVerificationSend{EmailVerificationID: "ev-1"}

	// reads makes the workflow read an EmailVerification for email of a User
	// whose preferred language is en, and owner as who has the address.
	reads := func(d *verificationDeps, email string, owner *entity.User) *entity.EmailVerification {
		v := d.verification(email, time.Minute)
		d.verifications.EXPECT().Get(mock.Anything, "ev-1").Return(v, nil)
		d.user(false)
		if owner == nil {
			d.users.EXPECT().GetByEmail(mock.Anything, email).Return(nil, apperr.New(codes.NotFound, "nobody"))
		} else {
			d.users.EXPECT().GetByEmail(mock.Anything, email).Return(owner, nil)
		}
		return v
	}
	sent := &entity.EmailVerification{ID: "ev-1", UserID: "user-1"}

	t.Run("code sent", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email-verification/send "Code sent"
		d := newVerificationDeps(t)
		reads(d, "new@example.com", nil)
		d.emails.creates(entity.EmailKindEmailVerificationCode, "email-1")
		d.emails.notFound("email-1")
		d.mailer.EXPECT().SendCode(mock.Anything, "email-1", sent, "en").Return("msg-1", nil).Once()

		_, err := d.uc.RunSend(ctx, &inlineFlow{}, in)

		assert.NoError(t, err)
	})

	t.Run("own address", func(t *testing.T) {
		t.Parallel()
		d := newVerificationDeps(t)
		reads(d, "fan@example.com", &entity.User{ID: "user-1"})
		d.emails.creates(entity.EmailKindEmailVerificationCode, "email-1")
		d.emails.notFound("email-1")
		d.mailer.EXPECT().SendCode(mock.Anything, "email-1", sent, "en").Return("msg-1", nil).Once()

		_, err := d.uc.RunSend(ctx, &inlineFlow{}, in)

		assert.NoError(t, err)
	})

	t.Run("taken address", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email-verification/send "Taken address"
		d := newVerificationDeps(t)
		reads(d, "taken@example.com", &entity.User{ID: "user-2"})
		d.emails.creates(entity.EmailKindEmailAddressTaken, "email-1")
		d.emails.notFound("email-1")
		d.mailer.EXPECT().SendAddressTakenEmail(mock.Anything, "email-1", sent, "en").Return("msg-1", nil).Once()

		_, err := d.uc.RunSend(ctx, &inlineFlow{}, in)

		assert.NoError(t, err, "no code is sent")
	})

	t.Run("replaced before it was sent", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email-verification/send "Replaced before it was sent"
		d := newVerificationDeps(t)
		d.verifications.EXPECT().Get(mock.Anything, "ev-1").Return(nil, apperr.New(codes.NotFound, "replaced"))

		_, err := d.uc.RunSend(ctx, &inlineFlow{}, in)

		assert.NoError(t, err, "nothing is sent")
	})

	t.Run("replaced between two tries", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email-verification/send "Replaced between two tries"
		d := newVerificationDeps(t)
		reads(d, "new@example.com", nil)
		d.emails.creates(entity.EmailKindEmailVerificationCode, "email-1")
		d.emails.notFound("email-1")
		d.mailer.EXPECT().SendCode(mock.Anything, "email-1", sent, "en").
			Return("", apperr.New(codes.FailedPrecondition, "the code stopped working"))

		_, err := d.uc.RunSend(ctx, &inlineFlow{}, in)

		assert.NoError(t, err, "finished without an email and without an admin")
	})

	t.Run("mail service down", func(t *testing.T) {
		t.Parallel()
		// The step fails with Unavailable, which the engine tries again until
		// the workflow's deadline (see "own email" of Create and the engine's
		// deadline tests).
		// @spec components/usecase/email-verification/send "Mail service back after 5 minutes"
		d := newVerificationDeps(t)
		reads(d, "new@example.com", nil)
		d.emails.creates(entity.EmailKindEmailVerificationCode, "email-1")
		d.emails.finder.EXPECT().Find(mock.Anything, "email-1").Return("", false, nil).Twice()
		d.mailer.EXPECT().SendCode(mock.Anything, "email-1", sent, "en").
			Return("", apperr.New(codes.Unavailable, "mail service")).Once()
		d.mailer.EXPECT().SendCode(mock.Anything, "email-1", sent, "en").Return("msg-1", nil).Once()
		flow := newReplayFlow()

		_, err := d.uc.RunSend(ctx, flow, in)
		require.ErrorIs(t, err, apperr.ErrUnavailable)
		_, err = d.uc.RunSend(ctx, flow, in)

		assert.NoError(t, err)
	})
}

// anyUsers lets every User ask for a verification of any address: the limits
// are all that can refuse a call.
func (d *verificationDeps) anyUsers() {
	d.users.EXPECT().Get(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, id string) (*entity.User, error) {
			return &entity.User{ID: id, Email: id + "@example.com", PreferredLanguage: "en"}, nil
		})
	d.verifications.EXPECT().GetByUserID(mock.Anything, mock.Anything).Return(nil, apperr.New(codes.NotFound, "none"))
	d.verifications.EXPECT().Create(mock.Anything, mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, userID, email string) (*entity.EmailVerification, error) {
			return &entity.EmailVerification{ID: "ev-new", UserID: userID, Email: email, CreateTime: d.now}, nil
		})
}

func TestEmailVerificationUseCase_Create_Limits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// @spec components/usecase/email-verification/create "Several Users name one address"
	// @spec components/usecase/email-verification/create "Another address"
	t.Run("one address gets 3 emails whoever asks", func(t *testing.T) {
		t.Parallel()
		d := newVerificationDeps(t)
		d.anyUsers()
		for _, ask := range []struct{ userID, email string }{
			{"user-1", "new@example.com"}, {"user-2", "New@Example.com"}, {"user-3", "new@example.com"},
		} {
			_, err := d.uc.Create(ctx, ask.userID, new(ask.email))
			require.NoError(t, err)
		}

		_, err := d.uc.Create(ctx, "user-4", new("new@example.com"))

		assert.ErrorIs(t, err, apperr.ErrResourceExhausted)
		assert.Len(t, d.startedWorkflows(), 3, "no fourth email")

		_, err = d.uc.Create(ctx, "user-4", new("other@example.com"))

		require.NoError(t, err)
		assert.Len(t, d.startedWorkflows(), 4)
	})

	// @spec components/usecase/email-verification/create "Eleventh code in a day"
	t.Run("a user gets 10 codes in 24 hours", func(t *testing.T) {
		t.Parallel()
		d := newVerificationDeps(t)
		d.anyUsers()
		for i := range 10 {
			d.now = d.now.Add(11 * time.Minute)
			_, err := d.uc.Create(ctx, "user-1", new(fmt.Sprintf("a%d@example.com", i)))
			require.NoError(t, err)
		}
		d.now = d.now.Add(11 * time.Minute)

		_, err := d.uc.Create(ctx, "user-1", new("eleventh@example.com"))

		assert.ErrorIs(t, err, apperr.ErrResourceExhausted)
		assert.Len(t, d.startedWorkflows(), 10)
	})

	// @spec components/usecase/email-verification/create "User over the limit names an address"
	t.Run("a refused user does not use up the limit of an address", func(t *testing.T) {
		t.Parallel()
		d := newVerificationDeps(t)
		d.anyUsers()
		for i := range 3 {
			_, err := d.uc.Create(ctx, "user-1", new(fmt.Sprintf("a%d@example.com", i)))
			require.NoError(t, err)
		}
		for range 5 {
			_, err := d.uc.Create(ctx, "user-1", new("new@example.com"))
			require.ErrorIs(t, err, apperr.ErrResourceExhausted)
		}

		_, err := d.uc.Create(ctx, "user-2", new("new@example.com"))

		assert.NoError(t, err)
	})
}

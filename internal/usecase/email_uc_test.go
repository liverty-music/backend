package usecase_test

import (
	"context"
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
)

// emailDeps are the ports of an EmailUseCase under test.
type emailDeps struct {
	emails *entitymocks.MockEmailRepository
	finder *entitymocks.MockEmailFinder
	uc     *usecase.EmailUseCase
	// waits are the waits the use case asked for before an ask of the finder.
	waits []time.Duration
}

func newEmailDeps(t *testing.T) *emailDeps {
	t.Helper()
	d := &emailDeps{
		emails: entitymocks.NewMockEmailRepository(t),
		finder: entitymocks.NewMockEmailFinder(t),
	}
	d.uc = usecase.NewEmailUseCaseWithWait(d.emails, d.finder, func(_ context.Context, wait time.Duration) error {
		d.waits = append(d.waits, wait)
		return nil
	})
	return d
}

// creates makes the Email store return an Email with id for kind.
func (d *emailDeps) creates(kind entity.EmailKind, id string) {
	d.emails.EXPECT().Create(mock.Anything, kind).Return(&entity.Email{ID: id, Kind: kind}, nil)
}

// acceptsAny lets the use case create any number of Emails, with the id
// email-1, and the mail service have no message for any of them: for a test
// that is about what its workflow does around the email.
func (d *emailDeps) acceptsAny() {
	d.emails.EXPECT().Create(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, kind entity.EmailKind) (*entity.Email, error) {
			return &entity.Email{ID: "email-1", Kind: kind}, nil
		}).Maybe()
	d.finder.EXPECT().Find(mock.Anything, mock.Anything).Return("", false, nil).Maybe()
}

// notFound makes the mail service have no message for the Email.
func (d *emailDeps) notFound(id string) {
	d.finder.EXPECT().Find(mock.Anything, id).Return("", false, nil)
}

// sentEmail is a send behavior that counts its calls.
type sentEmail struct {
	ids   []string
	calls int
	// results are the failures of the first calls, then success.
	results []error
}

func (s *sentEmail) send(_ context.Context, emailID string, _ string) (string, error) {
	s.calls++
	s.ids = append(s.ids, emailID)
	if len(s.results) >= s.calls {
		if err := s.results[s.calls-1]; err != nil {
			return "", err
		}
	}
	return "msg-" + emailID, nil
}

func request(s *sentEmail, maxTries int) usecase.EmailRequest[string] {
	return usecase.EmailRequest[string]{
		Kind:     entity.EmailKindLotteryLoss,
		Prepare:  func(context.Context) (string, bool, error) { return "content", true, nil },
		Send:     s.send,
		MaxTries: maxTries,
	}
}

func TestSendEmail(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	unavailable := apperr.New(codes.Unavailable, "mail service")

	t.Run("first send", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email/send "First send"
		d := newEmailDeps(t)
		d.creates(entity.EmailKindLotteryLoss, "email-1")
		d.notFound("email-1")
		s := &sentEmail{}

		out, err := usecase.SendEmail(ctx, &inlineFlow{}, d.uc, request(s, 0))

		require.NoError(t, err)
		assert.Equal(t, 1, s.calls, "one email")
		assert.Equal(t, []string{"email-1"}, s.ids, "it carries the Email id")
		assert.True(t, out.Sent)
		assert.Equal(t, "msg-email-1", out.MessageID, "the step keeps the message id")
		assert.Equal(t, "content", out.Content)
		assert.Empty(t, d.waits, "a first run asks at once")
	})

	t.Run("already there", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email/send "Already there"
		d := newEmailDeps(t)
		d.creates(entity.EmailKindLotteryLoss, "email-1")
		d.finder.EXPECT().Find(mock.Anything, "email-1").Return("msg-9", true, nil)
		s := &sentEmail{}

		out, err := usecase.SendEmail(ctx, &inlineFlow{}, d.uc, request(s, 0))

		require.NoError(t, err)
		assert.Zero(t, s.calls, "nothing is sent")
		assert.Equal(t, "msg-9", out.MessageID)
	})

	t.Run("stopped after the email was accepted", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email/send "Stopped after the email was accepted"
		// @spec components/usecase/email/send "Taken up again after a stop"
		d := newEmailDeps(t)
		d.creates(entity.EmailKindLotteryLoss, "email-1")
		d.finder.EXPECT().Find(mock.Anything, "email-1").Return("", false, nil).Once()
		d.finder.EXPECT().Find(mock.Anything, "email-1").Return("msg-email-1", true, nil).Once()
		s := &sentEmail{}
		flow := &stoppingFlow{replayFlow: newReplayFlow(), after: "send email"}

		_, err := usecase.SendEmail(ctx, flow, d.uc, request(s, 0))
		require.ErrorIs(t, err, errStopped)
		require.Equal(t, 1, s.calls, "the mail service accepted the email")
		flow.after = ""
		flow.resumed = true
		out, err := usecase.SendEmail(ctx, flow, d.uc, request(s, 0))

		require.NoError(t, err)
		assert.Equal(t, 1, s.calls, "one email exists")
		assert.Equal(t, "msg-email-1", out.MessageID)
		assert.Equal(t, []time.Duration{time.Minute}, d.waits, "a run taken up again waits 1 minute before it asks")
	})

	t.Run("stopped before the email was handed over", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email/send "Stopped before the email was handed over"
		// @spec components/entity/email "Send step run again"
		d := newEmailDeps(t)
		d.creates(entity.EmailKindLotteryLoss, "email-1")
		d.finder.EXPECT().Find(mock.Anything, "email-1").Return("", false, nil).Once()
		s := &sentEmail{}
		flow := newReplayFlow()
		flow.stopAt = "send email"

		_, err := usecase.SendEmail(ctx, flow, d.uc, request(s, 0))
		require.ErrorIs(t, err, errStopped)
		flow.stopAt = ""
		flow.resumed = true
		_, err = usecase.SendEmail(ctx, flow, d.uc, request(s, 0))

		require.NoError(t, err)
		assert.Equal(t, 1, s.calls, "the email is sent once")
		assert.Equal(t, []string{"email-1"}, s.ids, "the create step is not run again: the same Email id")
	})

	t.Run("stopped right after the Email was stored", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/email/create "Stopped after the insert"
		// The Email and the step's result are stored by one transaction, so
		// a stop after the insert leaves both: the step is not run again.
		d := newEmailDeps(t)
		d.emails.EXPECT().Create(mock.Anything, entity.EmailKindLotteryLoss).
			Return(&entity.Email{ID: "email-1", Kind: entity.EmailKindLotteryLoss}, nil).Once()
		d.finder.EXPECT().Find(mock.Anything, "email-1").Return("", false, nil).Once()
		s := &sentEmail{}
		flow := &recordThenStopFlow{replayFlow: newReplayFlow(), after: "create email"}

		_, err := usecase.SendEmail(ctx, flow, d.uc, request(s, 0))
		require.ErrorIs(t, err, errStopped)
		flow.after = ""
		flow.resumed = true
		_, err = usecase.SendEmail(ctx, flow, d.uc, request(s, 0))

		require.NoError(t, err)
		assert.Equal(t, []string{"email-1"}, s.ids, "one Email exists, and the run sends for it")
	})

	t.Run("two requests send two emails", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/email "Two requests"
		// @spec components/infrastructure/backend/process/durable-workflows "Two requests"
		// Each request is a run of its own, which creates its own Email.
		d := newEmailDeps(t)
		d.emails.EXPECT().Create(mock.Anything, entity.EmailKindPasskeyRegistrationLink).
			Return(&entity.Email{ID: "email-1", Kind: entity.EmailKindPasskeyRegistrationLink}, nil).Once()
		d.emails.EXPECT().Create(mock.Anything, entity.EmailKindPasskeyRegistrationLink).
			Return(&entity.Email{ID: "email-2", Kind: entity.EmailKindPasskeyRegistrationLink}, nil).Once()
		d.finder.EXPECT().Find(mock.Anything, mock.Anything).Return("", false, nil).Twice()
		s := &sentEmail{}
		req := request(s, 0)
		req.Kind = entity.EmailKindPasskeyRegistrationLink

		_, err := usecase.SendEmail(ctx, newReplayFlow(), d.uc, req)
		require.NoError(t, err)
		_, err = usecase.SendEmail(ctx, newReplayFlow(), d.uc, req)
		require.NoError(t, err)

		assert.Equal(t, []string{"email-1", "email-2"}, s.ids, "each request sends its own email")
	})

	t.Run("timeout after the mail service accepted", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email/send "Timeout after the mail service accepted"
		d := newEmailDeps(t)
		d.creates(entity.EmailKindLotteryLoss, "email-1")
		d.finder.EXPECT().Find(mock.Anything, "email-1").Return("", false, nil).Once()
		d.finder.EXPECT().Find(mock.Anything, "email-1").Return("msg-1", true, nil).Once()
		s := &sentEmail{results: []error{apperr.New(codes.DeadlineExceeded, "timeout")}}
		flow := &retryingFlow{}

		out, err := usecase.SendEmail(ctx, flow, d.uc, request(s, 0))

		require.NoError(t, err)
		assert.Equal(t, 1, s.calls, "the next try found the message and sent nothing")
		assert.Equal(t, "msg-1", out.MessageID)
	})

	t.Run("never arrived", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email/send "Never arrived"
		// @spec components/infrastructure/backend/process/durable-workflows "Email provider unavailable"
		d := newEmailDeps(t)
		d.creates(entity.EmailKindLotteryLoss, "email-1")
		d.finder.EXPECT().Find(mock.Anything, "email-1").Return("", false, nil).Twice()
		s := &sentEmail{results: []error{unavailable}}
		flow := &retryingFlow{}

		out, err := usecase.SendEmail(ctx, flow, d.uc, request(s, 0))

		require.NoError(t, err)
		assert.Equal(t, 2, s.calls, "the next try sends it")
		assert.Equal(t, "msg-email-1", out.MessageID)
		assert.Equal(t, 64*time.Second, flow.options.RetryInterval, "the step waits at least a minute before a retry")
	})

	t.Run("limit reached", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email/send "Limit reached"
		d := newEmailDeps(t)
		d.creates(entity.EmailKindLotteryLoss, "email-1")
		d.finder.EXPECT().Find(mock.Anything, "email-1").Return("", false, nil)
		s := &sentEmail{results: []error{unavailable, unavailable, unavailable, unavailable, unavailable}}
		flow := &retryingFlow{}

		_, err := usecase.SendEmail(ctx, flow, d.uc, request(s, 4))

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.Equal(t, 4, s.calls, "4 tries")
	})

	t.Run("mail service cannot be asked", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email/send "Mail service cannot be asked"
		d := newEmailDeps(t)
		d.creates(entity.EmailKindLotteryLoss, "email-1")
		d.finder.EXPECT().Find(mock.Anything, "email-1").Return("", false, unavailable).Once()
		d.finder.EXPECT().Find(mock.Anything, "email-1").Return("", false, nil).Once()
		s := &sentEmail{}
		flow := &retryingFlow{}

		_, err := usecase.SendEmail(ctx, flow, d.uc, request(s, 0))

		require.NoError(t, err)
		assert.Equal(t, 2, flow.tries, "the step is tried again")
		assert.Equal(t, 1, s.calls, "nothing was sent while the mail service could not be asked")
	})

	t.Run("nothing to send", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email/send "Nothing to send"
		d := newEmailDeps(t)
		d.creates(entity.EmailKindLotteryLoss, "email-1")
		d.finder.EXPECT().Find(mock.Anything, "email-1").Return("", false, nil)
		s := &sentEmail{results: []error{apperr.New(codes.FailedPrecondition, "verified")}}
		flow := &retryingFlow{}

		_, err := usecase.SendEmail(ctx, flow, d.uc, request(s, 0))

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Equal(t, 1, s.calls, "it is not tried again")
		assert.Equal(t, 1, flow.tries)
	})

	t.Run("nothing to say creates no Email", func(t *testing.T) {
		t.Parallel()
		d := newEmailDeps(t)
		s := &sentEmail{}
		req := request(s, 0)
		req.Prepare = func(context.Context) (string, bool, error) { return "content", false, nil }

		out, err := usecase.SendEmail(ctx, &inlineFlow{}, d.uc, req)

		require.NoError(t, err)
		assert.False(t, out.Sent)
		assert.Equal(t, "content", out.Content, "the caller still gets what Prepare read")
		assert.Zero(t, s.calls)
	})

	t.Run("the step records no code or link", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/email/send "First send"
		// @spec components/infrastructure/backend/process/durable-workflows "Code carried by the step's email"
		d := newEmailDeps(t)
		d.creates(entity.EmailKindLotteryLoss, "email-1")
		d.notFound("email-1")
		flow := newReplayFlow()

		_, err := usecase.SendEmail(ctx, flow, d.uc, request(&sentEmail{}, 0))

		require.NoError(t, err)
		assert.JSONEq(t, `{"send":true,"email_id":"email-1","content":"content"}`, string(flow.recorded["create email"]))
		assert.JSONEq(t, `"msg-email-1"`, string(flow.recorded["send email"]), "the send step keeps only the message id")
	})
}

// stoppingFlow stops after the step named after has run, before its result is
// recorded, as a worker that is killed while the mail service answers.
type stoppingFlow struct {
	*replayFlow
	after string
}

func (f *stoppingFlow) Step(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	if name != f.after {
		return f.replayFlow.Step(ctx, name, fn, opts...)
	}
	if _, err := fn(ctx); err != nil {
		return nil, err
	}
	return nil, errStopped
}

func (f *stoppingFlow) Transaction(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	return f.Step(ctx, name, fn, opts...)
}

// recordThenStopFlow stops after the transaction named after has committed
// and recorded its result, as a worker that is killed right after the commit.
type recordThenStopFlow struct {
	*replayFlow
	after string
}

func (f *recordThenStopFlow) Transaction(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	out, err := f.replayFlow.Transaction(ctx, name, fn, opts...)
	if err != nil {
		return nil, err
	}
	if name == f.after {
		return nil, errStopped
	}
	return out, nil
}

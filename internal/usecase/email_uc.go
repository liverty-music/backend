package usecase

import (
	"context"
	"log/slog"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
)

// Step names of [SendEmail], so a workflow that sends an email has these two
// recorded steps.
const (
	emailCreateStep = "create email"
	emailSendStep   = "send email"
)

// emailRecoveryWait is how long the send step of a run that was taken up again
// waits before it asks the mail service for the message: the mail service lists
// a message some seconds after it accepts it, and DBOS runs the step again at
// once when the process stopped during it.
const emailRecoveryWait = time.Minute

// EmailUseCase sends the emails of the workflows. Every email goes through
// [SendEmail]: one that fails for the moment is tried again, and a run that
// ran again after the mail service accepted the email sends no second one.
type EmailUseCase struct {
	emails entity.EmailRepository
	finder entity.EmailFinder
	// wait waits d, or fails when ctx ends first.
	wait func(ctx context.Context, d time.Duration) error
}

// NewEmailUseCase creates the EmailUseCase over the Email store and the mail
// service's search.
func NewEmailUseCase(emails entity.EmailRepository, finder entity.EmailFinder) *EmailUseCase {
	return &EmailUseCase{emails: emails, finder: finder, wait: sleep}
}

// sleep waits d, or fails with the cause of ctx when it ends first.
func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return apperr.Wrap(ctx.Err(), codes.DeadlineExceeded, "wait before asking the mail service")
	case <-timer.C:
		return nil
	}
}

// EmailRequest is one email for [SendEmail]. C is what the email needs from
// the rows it is about: the address, the language and the fields of the body.
// It is recorded as JSON by the step that creates the Email, so it never holds
// a code or a link, which the send behavior issues itself.
type EmailRequest[C any] struct {
	// Kind is which email it is.
	Kind entity.EmailKind
	// Prepare reads what the email is about, in the transaction that creates
	// the Email. It returns send false when nothing is to be sent, and then
	// no Email is created; the content is returned to the caller either way.
	Prepare func(ctx context.Context) (content C, send bool, err error)
	// Send hands the email to the mail service with the Email id, and returns
	// the id the mail service gave the message. It is the send behavior of the
	// kind.
	Send func(ctx context.Context, emailID string, content C) (messageID string, err error)
	// MaxTries limits the tries of the send step, the first included; zero
	// means no limit but the workflow's deadline.
	MaxTries int
}

// EmailOutcome is what [SendEmail] reports.
type EmailOutcome[C any] struct {
	// Content is what Prepare returned.
	Content C
	// Sent is false when Prepare found nothing to send.
	Sent bool
	// MessageID is the id the mail service gave the message; empty when the
	// mail service was not asked to deliver it.
	MessageID string
}

// createdEmail is what the create step records.
type createdEmail[C any] struct {
	Send    bool   `json:"send"`
	EmailID string `json:"email_id,omitempty"`
	Content C      `json:"content"`
}

// SendEmail sends one email as two steps of the workflow f runs: it creates
// the Email and reads what the email is about in a transaction, then, in the
// step that sends, asks the mail service for the message of that Email and
// calls req.Send only when there is none.
//
// The send step fails with Unavailable or DeadlineExceeded when the mail
// service cannot be asked or answers for the moment, and is tried again after
// 1 minute, then at doubling intervals of at most 1 hour, until the
// workflow's deadline or req.MaxTries. Any other failure ends the step and the
// workflow with it. A caller never retries around SendEmail.
//
// An email may be sent a second time when the mail service lists it only after
// the next try asked, when two runs of one workflow execute at once, when an
// admin runs the workflow again from its start, or when the step runs again
// after the mail service's retention period has passed since an unrecorded
// send.
func SendEmail[C any](ctx context.Context, f Flow, uc *EmailUseCase, req EmailRequest[C]) (EmailOutcome[C], error) {
	created, err := Transaction(ctx, f, emailCreateStep, func(ctx context.Context) (createdEmail[C], error) {
		content, send, err := req.Prepare(ctx)
		if err != nil || !send {
			return createdEmail[C]{Content: content}, err
		}
		email, err := uc.emails.Create(ctx, req.Kind)
		if err != nil {
			return createdEmail[C]{}, err
		}
		return createdEmail[C]{Send: true, EmailID: email.ID, Content: content}, nil
	})
	if err != nil || !created.Send {
		return EmailOutcome[C]{Content: created.Content}, err
	}

	// A run taken up again waits before its first ask; the tries of one call
	// of the step do not wait again.
	waited := !f.Resumed()
	messageID, err := Step(ctx, f, emailSendStep, func(ctx context.Context) (string, error) {
		if !waited {
			waited = true
			if err := uc.wait(ctx, emailRecoveryWait); err != nil {
				return "", err
			}
		}
		id, found, err := uc.finder.Find(ctx, created.EmailID)
		if err != nil || found {
			return id, err
		}
		return req.Send(ctx, created.EmailID, created.Content)
	}, WithRetryInterval(emailRetryInterval), WithMaxTries(req.MaxTries))
	if err != nil {
		return EmailOutcome[C]{Content: created.Content, Sent: true}, err
	}
	return EmailOutcome[C]{Content: created.Content, Sent: true, MessageID: messageID}, nil
}

// sendThroughEmailPatch is the patch under which a workflow that sent its email
// in a step of its own sends it through [SendEmail]. A run that started before
// it keeps its steps.
const sendThroughEmailPatch = "send-through-email-usecase"

// renderedEmail is what the create step of an email records for an email that
// is about an Order, an entry or a listing: the address, the finished subject
// and body, and the push that follows the email. It holds no code or link.
type renderedEmail struct {
	// To is the user's email address.
	To string `json:"to,omitempty"`
	// Subject is the email subject line.
	Subject string `json:"subject,omitempty"`
	// TextBody is the plain-text email body.
	TextBody string `json:"text_body,omitempty"`
	// Push is the notification started after the email; nil when none.
	Push *DeliverRequest `json:"push,omitempty"`
}

// emailWorkflowID names a workflow of one email after what it is about, so a
// repeated announcement starts nothing new.
func emailWorkflowID(workflow, key string) string { return workflow + ":" + key }

// startEmailWorkflow starts the workflow that sends one email, named after
// key.
func (uc *notificationUseCase) startEmailWorkflow(ctx context.Context, workflow, key string, input any) error {
	if err := uc.workflows.Start(ctx, workflow, emailWorkflowID(workflow, key), input, WithTimeout(messageTimeout)); err != nil {
		return apperr.Wrap(err, codes.Unavailable, "start "+workflow, slog.String("key", key))
	}
	return nil
}

// startPush starts the push that follows an email. It outlives the workflow,
// which ends right after starting it.
func startPush(ctx context.Context, f Flow, key string, push *DeliverRequest) error {
	if push == nil {
		return nil
	}
	return f.Start(context.WithoutCancel(ctx), WorkflowDeliverNotification,
		deliverWorkflowID(push.Type, key), *push, WithTimeout(deliverTimeout))
}

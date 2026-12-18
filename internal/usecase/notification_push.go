package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
)

// WorkflowSendPush is the registered name of NotificationUseCase.RunSendPush.
const WorkflowSendPush = "send-push"

// pushRetryInterval is the wait before the first retry of a send the push
// service did not take; it doubles up to an hour until the workflow's deadline.
const pushRetryInterval = time.Minute

// SendPushRequest is the input of the send-push workflow: one rendered message
// for one browser of a fan.
type SendPushRequest struct {
	// NotificationID is the recorded Notification the message belongs to.
	NotificationID string `json:"notification_id"`
	// UserID is the fan.
	UserID string `json:"user_id"`
	// SubscriptionID is the fan's PushSubscription the message goes to. The
	// request holds no push address or key: the run reads them.
	SubscriptionID string `json:"subscription_id"`
	// Payload is the message, with the Notification's id stamped in.
	Payload entity.NotificationPayload `json:"payload"`
}

// PushSendOutcome is how a send ended.
type PushSendOutcome string

const (
	// PushSendAccepted means the push service accepted the message.
	PushSendAccepted PushSendOutcome = "accepted"
	// PushSendGone means the browser is gone: its PushSubscription no longer
	// exists, or the push service said it is no longer valid and it was
	// removed.
	PushSendGone PushSendOutcome = "gone"
)

// sendPushID names a send-push workflow after the notification and the browser,
// so a repeated request starts nothing new.
func sendPushID(notificationID, subscriptionID string) string {
	return "send-push:" + notificationID + ":" + subscriptionID
}

// RunSendPush implements [NotificationUseCase].
func (uc *notificationUseCase) RunSendPush(ctx context.Context, f Flow, in SendPushRequest) (PushSendOutcome, error) {
	return Step(ctx, f, "send", func(ctx context.Context) (PushSendOutcome, error) {
		return uc.sendPush(ctx, in)
	}, WithRetryInterval(pushRetryInterval))
}

// sendPush sends the message to the browser. A browser whose PushSubscription
// was removed meanwhile, or that the push service no longer knows, is gone; a
// push service that does not answer is a temporary failure (Unavailable or
// DeadlineExceeded) the step tries again; anything else fails the run.
func (uc *notificationUseCase) sendPush(ctx context.Context, in SendPushRequest) (PushSendOutcome, error) {
	subs, err := uc.pushSubRepo.ListByUserIDs(ctx, []string{in.UserID})
	if err != nil {
		return "", err
	}
	var sub *entity.PushSubscription
	for _, s := range subs {
		if s.ID == in.SubscriptionID {
			sub = s
			break
		}
	}
	if sub == nil {
		return PushSendGone, nil
	}
	payload, err := json.Marshal(in.Payload)
	if err != nil {
		return "", apperr.Wrap(err, codes.Internal, "marshal the push payload")
	}
	err = uc.sender.Send(ctx, payload, in.Payload.Tag, sub)
	switch {
	case err == nil:
		return PushSendAccepted, nil
	case errors.Is(err, apperr.ErrNotFound):
		// Scoped cleanup: delete only the dead (userID, endpoint) pair, without
		// an unsubscription being announced.
		if err := uc.pushSubRepo.DeleteGone(ctx, sub.UserID, sub.Endpoint); err != nil {
			return "", err
		}
		return PushSendGone, nil
	default:
		return "", err
	}
}

// renderedNotification is the message a request renders to.
type renderedNotification struct {
	// Gone is true when a record the subject names no longer exists, so nothing
	// is recorded or sent.
	Gone bool `json:"gone"`
	// Payload is the message, before the Notification's id is stamped in.
	Payload entity.NotificationPayload `json:"payload"`
}

// recordedNotification is a recorded Notification and the message to push for
// it.
type recordedNotification struct {
	ID      string                     `json:"id"`
	Payload entity.NotificationPayload `json:"payload"`
}

// pushTargets are the browsers a message goes to.
type pushTargets struct {
	// SubscriptionIDs are the PushSubscriptions, one send-push workflow each.
	SubscriptionIDs []string `json:"subscription_ids"`
	// Failure is why the browsers could not be listed; empty when they were.
	Failure string `json:"failure"`
}

// pushOutcome is how the sends of a message ended, with what the report needs.
type pushOutcome struct {
	Status DeliveryStatus `json:"status"`
	// Reason says why, when Status is Failed.
	Reason string `json:"reason"`
	// Category is the bounded failure category, "none" when delivered.
	Category string `json:"category"`
	// Sends is how each send ended, as the push-send metric labels it:
	// "success", "gone" or "error".
	Sends []string `json:"sends"`
}

// pushDelivery runs the steps that deliver one notification to every browser
// of a fan. The deliver-notification and the deliver-reminder workflows both
// compose it.
type pushDelivery struct {
	notificationDeliveryDeps
	workflows Workflows
}

// delivered is how a request ended: the recorded Notification's id, empty when
// its subject no longer exists, and the outcome of its sends.
type delivered struct {
	NotificationID string
	Outcome        pushOutcome
}

// deliverToEachBrowser is the steps of the deliver-notification workflow.
func (uc *notificationUseCase) deliverToEachBrowser(ctx context.Context, f Flow, in DeliverRequest) (string, error) {
	pd := pushDelivery{notificationDeliveryDeps: uc.deps(), workflows: uc.workflows}
	res, err := pd.deliver(ctx, f, in, time.Time{})
	if err != nil {
		return "", err
	}
	return res.NotificationID, pd.report(ctx, f, in, res)
}

// deliver renders, records and sends the notification of the request, and
// returns how it ended. The sends end by expire when it is set, and otherwise
// after a day. Reporting is the caller's, once.
func (pd pushDelivery) deliver(ctx context.Context, f Flow, in DeliverRequest, expire time.Time) (delivered, error) {
	d := pd.notificationDeliveryDeps
	rendered, err := Step(ctx, f, "render", func(ctx context.Context) (renderedNotification, error) {
		return d.render(ctx, in)
	})
	if err != nil {
		return delivered{}, err
	}
	if rendered.Gone {
		failed := pushOutcome{Status: DeliveryStatusFailed, Reason: NotificationFailureReasonSubjectGone, Category: deliveryFailureReasonSubjectGone}
		return delivered{Outcome: failed}, nil
	}

	recorded, err := Transaction(ctx, f, "record", func(ctx context.Context) (recordedNotification, error) {
		n := &entity.Notification{UserID: in.UserID, Type: in.Type, Subject: in.Subject}
		if err := d.notificationRepo.Create(ctx, n); err != nil {
			return recordedNotification{}, err
		}
		payload := rendered.Payload
		n.Stamp(&payload)
		return recordedNotification{ID: n.ID, Payload: payload}, nil
	})
	if err != nil {
		return delivered{}, err
	}

	targets, err := Step(ctx, f, "list the browsers", func(ctx context.Context) (pushTargets, error) {
		return d.listBrowsers(ctx, in.UserID)
	})
	if err != nil {
		return delivered{}, err
	}
	if failed, ok := targets.failure(); ok {
		return delivered{NotificationID: recorded.ID, Outcome: failed}, nil
	}
	if err := startSends(ctx, f, recorded, in.UserID, targets.SubscriptionIDs, expire); err != nil {
		return delivered{}, err
	}

	outcome, err := Step(ctx, f, "collect the sends", func(ctx context.Context) (pushOutcome, error) {
		return pd.collectSends(ctx, recorded.ID, targets.SubscriptionIDs)
	})
	if err != nil {
		return delivered{}, err
	}
	return delivered{NotificationID: recorded.ID, Outcome: outcome}, nil
}

// render renders the message of the request from its subject, without
// recording anything.
func (d notificationDeliveryDeps) render(ctx context.Context, req DeliverRequest) (renderedNotification, error) {
	if err := req.Subject.Validate(req.Type); err != nil {
		return renderedNotification{}, err
	}
	user, err := d.subjects.Users.Get(ctx, req.UserID)
	if err != nil {
		return renderedNotification{}, fmt.Errorf("failed to read the notification's user: %w", err)
	}
	follows, err := d.subjects.Follows.ListByUser(ctx, req.UserID)
	if err != nil {
		return renderedNotification{}, fmt.Errorf("failed to read the follows of the notification's user: %w", err)
	}
	n := &entity.Notification{UserID: req.UserID, Type: req.Type, Subject: req.Subject}
	subject, err := d.subjects.load(ctx, n, user, follows)
	if errors.Is(err, errSubjectGone) {
		return renderedNotification{Gone: true}, nil
	}
	if err != nil {
		return renderedNotification{}, fmt.Errorf("failed to read the notification's subject: %w", err)
	}
	return renderedNotification{Payload: *n.Message(user.PreferredLanguage, subject).Payload()}, nil
}

// collectSends waits for the send-push workflows of the browsers and sums them
// up: Delivered when one was accepted, and otherwise Failed with the reason of
// the last one that failed. A send that failed for good, or ran out of its 24
// hours, is a failed send, not a failure of this step: its own run is the one
// reported for an admin.
func (pd pushDelivery) collectSends(ctx context.Context, notificationID string, subscriptionIDs []string) (pushOutcome, error) {
	out := pushOutcome{Status: DeliveryStatusFailed, Category: deliveryFailureReasonNone}
	var delivered bool
	for _, id := range subscriptionIDs {
		var result PushSendOutcome
		err := pd.workflows.Await(ctx, sendPushID(notificationID, id), messageTimeout+time.Minute, &result)
		switch {
		case err == nil && result == PushSendAccepted:
			delivered = true
			out.Sends = append(out.Sends, "success")
		case err == nil:
			out.Sends = append(out.Sends, "gone")
			out.Reason, out.Category = "push subscription gone (410)", deliveryFailureReasonGone
		case ctx.Err() != nil, errors.Is(err, apperr.ErrAborted):
			// This run was cancelled, or another execution owns it: DBOS decides.
			return pushOutcome{}, err
		case errors.Is(err, ErrWorkflowFailed), errors.Is(err, apperr.ErrCanceled), errors.Is(err, apperr.ErrNotFound):
			out.Sends = append(out.Sends, "error")
			out.Reason, out.Category = err.Error(), deliveryFailureReasonSendError
		default:
			// The engine could not answer: this step is tried again.
			return pushOutcome{}, err
		}
	}
	if delivered {
		out.Status, out.Reason, out.Category = DeliveryStatusDelivered, "", deliveryFailureReasonNone
	}
	return out, nil
}

// report records the outcome as metrics and logs, once: a step that has
// ended is not run again when the workflow resumes.
func (pd pushDelivery) report(ctx context.Context, f Flow, in DeliverRequest, res delivered) error {
	_, err := Step(ctx, f, "report the outcome", func(ctx context.Context) (struct{}, error) {
		for _, send := range res.Outcome.Sends {
			pd.metrics.RecordPushSend(ctx, send)
		}
		n := &entity.Notification{ID: res.NotificationID, UserID: in.UserID, Type: in.Type}
		pd.logOutcome(ctx, n, DeliveryOutcome{NotificationID: res.NotificationID, Status: res.Outcome.Status, FailureReason: res.Outcome.Reason}, res.Outcome.Category)
		return struct{}{}, nil
	})
	return err
}

// listBrowsers lists the fan's PushSubscriptions. A temporary failure is
// returned for the step to try again; any other is the target's Failure.
func (d notificationDeliveryDeps) listBrowsers(ctx context.Context, userID string) (pushTargets, error) {
	subs, err := d.pushSubRepo.ListByUserIDs(ctx, []string{userID})
	if isTransient(err) {
		return pushTargets{}, err
	}
	if err != nil {
		return pushTargets{Failure: "failed to list push subscriptions: " + err.Error()}, nil
	}
	ids := make([]string, 0, len(subs))
	for _, s := range subs {
		ids = append(ids, s.ID)
	}
	return pushTargets{SubscriptionIDs: ids}, nil
}

// failure returns the outcome of a message with no browser to send to, and
// whether that is the case.
func (t pushTargets) failure() (pushOutcome, bool) {
	switch {
	case t.Failure != "":
		return pushOutcome{Status: DeliveryStatusFailed, Reason: t.Failure, Category: deliveryFailureReasonListFailed}, true
	case len(t.SubscriptionIDs) == 0:
		return pushOutcome{Status: DeliveryStatusFailed, Reason: NotificationFailureReasonNoSubscription, Category: deliveryFailureReasonNoSubscription}, true
	}
	return pushOutcome{}, false
}

// startSends starts the send-push workflow of each browser. A send started
// outlives this run's cancellation and goes on to its own end; when this run
// is cancelled before a send starts, that send is not made.
func startSends(ctx context.Context, f Flow, n recordedNotification, userID string, subscriptionIDs []string, expire time.Time) error {

	for _, id := range subscriptionIDs {
		if err := ctx.Err(); err != nil {
			return err
		}
		req := SendPushRequest{NotificationID: n.ID, UserID: userID, SubscriptionID: id, Payload: n.Payload}
		var err error
		if expire.IsZero() {
			err = f.Start(context.WithoutCancel(ctx), WorkflowSendPush, sendPushID(n.ID, id), req, WithTimeout(messageTimeout))
		} else {
			err = f.Start(context.WithoutCancel(ctx), WorkflowSendPush, sendPushID(n.ID, id), req, WithDeadline(expire))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

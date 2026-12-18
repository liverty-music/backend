package usecase

import (
	"context"
	"strings"
	"time"

	"github.com/liverty-music/backend/internal/entity"
)

// WorkflowDeliverNotification is the registered name of
// NotificationUseCase.RunDeliver.
const WorkflowDeliverNotification = "deliver-notification"

// DeliverRequest is the input of the deliver-notification workflow: one
// notification for one fan.
type DeliverRequest struct {
	// UserID is the fan the notification is for.
	UserID string `json:"user_id"`
	// Type is what produced the notification.
	Type entity.NotificationType `json:"type"`
	// Subject names the records the notification is about.
	Subject entity.NotificationSubject `json:"subject"`
}

// deliverTimeout is the timeout of a deliver-notification run: the day its
// sends are tried, as send-push has, plus an hour for the steps before them, so
// a browser that stays down for the whole day ends its own run and not this
// one, which then still reports the outcome.
const deliverTimeout = messageTimeout + time.Hour

// deliverWorkflowID names a deliver-notification workflow after its business
// key, so a repeated request with the same key starts nothing new.
func deliverWorkflowID(typ entity.NotificationType, parts ...string) string {
	return "deliver:" + string(typ) + ":" + strings.Join(parts, ":")
}

// RunDeliver is the deliver-notification workflow. It renders the message
// (step), records the Notification (transaction), lists the fan's browsers
// (step), starts one send-push workflow for each browser and awaits them
// (step), so one browser that is down delays no other, and reports the outcome
// (step). It returns the Notification's id, empty when its subject no longer
// exists. A step that fails with Unavailable (the Notification cannot be
// recorded) is tried again.
func (uc *notificationUseCase) RunDeliver(ctx context.Context, f Flow, in DeliverRequest) (string, error) {
	patched, err := f.Patched(ctx, "deliver-to-each-browser")
	if err != nil {
		return "", err
	}
	if !patched {
		// A run started before the change delivers in one step.
		return Step(ctx, f, "deliver", func(ctx context.Context) (string, error) {
			outcome, err := uc.Deliver(ctx, in)
			if err != nil {
				return "", err
			}
			return outcome.NotificationID, nil
		})
	}
	return uc.deliverToEachBrowser(ctx, f, in)
}

// startDeliver starts the deliver-notification workflow id for the request.
func (uc *notificationUseCase) startDeliver(ctx context.Context, id string, req DeliverRequest) error {
	return uc.workflows.Start(ctx, WorkflowDeliverNotification, id, req, WithTimeout(deliverTimeout))
}

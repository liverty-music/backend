package usecase

import (
	"context"
	"log/slog"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/analyticslog"
	"github.com/pannpers/go-logging/logging"
)

// notificationDeliveryDeps bundles the entity ports and infrastructure needed
// to render and record a notification and to report its outcome. The
// deliver-notification and the deliver-reminder workflows compose it through
// [pushDelivery].
type notificationDeliveryDeps struct {
	notificationRepo entity.NotificationRepository
	pushSubRepo      entity.PushSubscriptionRepository
	subjects         SubjectDeps
	metrics          PushMetrics
	logger           *logging.Logger
}

// DeliveryStatus is whether the push channel accepted a notification's message.
type DeliveryStatus string

const (
	// DeliveryStatusDelivered means at least one browser's send was accepted by
	// the push service, not that a device displayed it.
	DeliveryStatusDelivered DeliveryStatus = "delivered"
	// DeliveryStatusFailed means no send was accepted.
	DeliveryStatusFailed DeliveryStatus = "failed"
)

// NotificationFailureReasonNoSubscription is the delivery failure reason recorded
// when a notification has no web-push endpoint to deliver to. Producers can branch
// on it to distinguish "the user simply has no push device" (a terminal outcome
// not worth retrying) from a transient send error.
const NotificationFailureReasonNoSubscription = "no active push subscription"

// NotificationFailureReasonSubjectGone is the failure reason when a record the
// subject names no longer exists, so nothing was recorded or sent.
const NotificationFailureReasonSubjectGone = "subject no longer exists"

// Bounded delivery-failure categories. They are the *label* attached to the
// delivery-outcome metric and the WARNING failure log, kept deliberately small so
// the signal stays low-cardinality and safe for a log-based-metric alert (the raw
// reason string carries the unbounded diagnostic detail separately).
const (
	deliveryFailureReasonNone           = "none"
	deliveryFailureReasonNoSubscription = "no_subscription"
	deliveryFailureReasonGone           = "gone"
	deliveryFailureReasonSendError      = "send_error"
	deliveryFailureReasonListFailed     = "list_failed"
	deliveryFailureReasonSubjectGone    = "subject_gone"
)

// logOutcome surfaces the outcome as an operational signal: a metric for every
// outcome (the alert needs a failed-vs-total ratio) and a log line marked for
// analytics, so delivery rates can be read over months. A delivery logs at
// INFO, a failure at WARNING with the bounded failure_reason as a label and the
// unbounded detail kept separate for debugging.
func (d notificationDeliveryDeps) logOutcome(ctx context.Context, req DeliverRequest, res delivered) {
	outcome := res.Outcome
	d.metrics.RecordDeliveryOutcome(ctx, string(outcome.Status), outcome.Category)
	attrs := []slog.Attr{
		slog.String("user_id", req.UserID),
		slog.String("notification_type", string(req.Type)),
	}
	if res.NotificationID != "" {
		attrs = append(attrs, slog.String("notification_id", res.NotificationID))
	}
	if outcome.Status == DeliveryStatusDelivered {
		d.logger.Info(ctx, "notification delivered", analyticslog.Attrs(analyticslog.TopicNotificationDelivery, attrs...)...)
		return
	}
	attrs = append(attrs,
		slog.String("failure_reason", outcome.Category),
		slog.String("failure_detail", outcome.Reason),
	)
	d.logger.Warn(ctx, "notification delivery failed", analyticslog.Attrs(analyticslog.TopicNotificationDelivery, attrs...)...)
}

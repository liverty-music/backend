package usecase

import (
	"context"
	"log/slog"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/analyticslog"
	"github.com/pannpers/go-logging/logging"
)

// TicketSaleReminderDeliveryUseCase delivers one requested reminder to the fan's
// browsers, once.
type TicketSaleReminderDeliveryUseCase interface {
	// RunDeliverReminder is the deliver-reminder workflow, started by
	// ScanDueReminders by name ([WorkflowDeliverReminder]). It issues one
	// sales_reminder notification with the steps of
	// [NotificationUseCase.RunDeliver].
	//
	//   - A reminder recorded as sent (AlreadySent) is not delivered again.
	//   - A request without a linked event is ignored with a warning; the scan
	//     always names one.
	//   - RecordSent is called only when the notification was delivered, or when
	//     the fan has no browser to deliver to. After any other failed outcome
	//     nothing is recorded.
	//
	// # Possible errors
	//
	//   - Any failure to check, render, record or start, unchanged. The step is
	//     tried again after Unavailable or DeadlineExceeded.
	RunDeliverReminder(ctx context.Context, f Flow, in entity.TicketSaleReminderDueData) (struct{}, error)
}

type ticketSaleReminderDeliveryUseCase struct {
	reminderRepo entity.TicketSaleReminderRepository
	// delivery holds what the notification's delivery reads and writes.
	delivery notificationDeliveryDeps
	// workflows awaits the sends of the push the deliver-reminder workflow
	// starts.
	workflows Workflows
	logger    *logging.Logger
}

// Compile-time interface compliance check.
var _ TicketSaleReminderDeliveryUseCase = (*ticketSaleReminderDeliveryUseCase)(nil)

// NewTicketSaleReminderDeliveryUseCase wires the reminder delivery use case.
func NewTicketSaleReminderDeliveryUseCase(
	reminderRepo entity.TicketSaleReminderRepository,
	notificationRepo entity.NotificationRepository,
	pushSubRepo entity.PushSubscriptionRepository,
	subjects SubjectDeps,
	workflows Workflows,
	metrics PushMetrics,
	logger *logging.Logger,
) *ticketSaleReminderDeliveryUseCase {
	return &ticketSaleReminderDeliveryUseCase{
		reminderRepo: reminderRepo,
		delivery: notificationDeliveryDeps{
			notificationRepo: notificationRepo,
			pushSubRepo:      pushSubRepo,
			subjects:         subjects,
			metrics:          metrics,
			logger:           logger,
		},
		workflows: workflows,
		logger:    logger,
	}
}

// logDeliveryOutcome records a structured log line for a terminal reminder
// delivery outcome. This log gives the delivery-reliability visibility
// (no_subscription / failed per stage) that operational telemetry needs. A log-based metric keys on the
// stable message "sales_reminder delivery outcome" and the `outcome` /
// `phase_stage` fields. Non-success outcomes are logged at Warn so they
// surface without a metric; the success case stays at Info.
func (uc *ticketSaleReminderDeliveryUseCase) logDeliveryOutcome(
	ctx context.Context,
	data entity.TicketSaleReminderDueData,
	stage entity.ReminderStage,
	outcome string,
) {
	attrs := analyticslog.Attrs(analyticslog.TopicNotificationDelivery,
		slog.String("outcome", outcome),
		slog.String("phase_stage", stage.String()),
		slog.String("user_id", data.UserID),
		slog.String("ticket_sale_id", data.TicketSaleID),
	)
	if outcome == "delivered" {
		uc.logger.Info(ctx, "sales_reminder delivery outcome", attrs...)
		return
	}
	uc.logger.Warn(ctx, "sales_reminder delivery outcome", attrs...)
}

package usecase

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/liverty-music/backend/internal/entity"
)

// WorkflowDeliverReminder is the registered name of
// TicketSaleReminderDeliveryUseCase.RunDeliverReminder.
const WorkflowDeliverReminder = "deliver-reminder"

// reminderWorkflowID names the reminder of the fan, sale and stage: every
// scan that requests it starts the same workflow, so it runs once however many
// scans find it due, and its own step retries are the retry.
func reminderWorkflowID(data entity.TicketSaleReminderDueData) string {
	return fmt.Sprintf("reminder:%s:%s:%d", data.UserID, data.TicketSaleID, data.Stage)
}

// RunDeliverReminder is the deliver-reminder workflow. It checks that the
// reminder is not recorded as sent (step), delivers the notification as
// deliver-notification does (steps), records the reminder as sent when it
// reached the fan or cannot (step, tried again until it is recorded) and
// reports the outcome (step). A run started before the change delivers in one
// step.
func (uc *ticketSaleReminderDeliveryUseCase) RunDeliverReminder(ctx context.Context, f Flow, in entity.TicketSaleReminderDueData) (struct{}, error) {
	patched, err := f.Patched(ctx, "deliver-reminder-steps")
	if err != nil {
		return struct{}{}, err
	}
	if !patched {
		return Step(ctx, f, "deliver", func(ctx context.Context) (struct{}, error) {
			return struct{}{}, uc.DeliverReminder(ctx, in)
		})
	}
	stage := entity.ReminderStage(in.Stage)
	saleID := entity.TicketSaleID(in.TicketSaleID)

	// A reminder already recorded as sent is not delivered again.
	already, err := Step(ctx, f, "already sent", func(ctx context.Context) (bool, error) {
		return uc.reminderRepo.AlreadySent(ctx, in.UserID, saleID, stage)
	})
	if err != nil || already {
		return struct{}{}, err
	}
	// A request without a linked event is a defensive skip: the scan always
	// names one, and an error would only run it again.
	if !entity.ReminderCanBeSent(in.LinkEventID) {
		uc.logger.Warn(ctx, "ticket_sale_reminder_delivery: no linked event, skipping",
			slog.String("user_id", in.UserID), slog.String("ticket_sale_id", in.TicketSaleID), slog.Int("stage", int(stage)))
		return struct{}{}, nil
	}

	req := DeliverRequest{
		UserID: in.UserID,
		Type:   entity.NotificationTypeSalesReminder,
		Subject: entity.NotificationSubject{
			TicketSaleID: in.TicketSaleID,
			Stage:        stage,
			EventID:      in.LinkEventID,
		},
	}
	pd := pushDelivery{notificationDeliveryDeps: uc.delivery, workflows: uc.workflows}
	res, err := pd.deliver(ctx, f, req, in.ExpireTime)
	if err != nil {
		return struct{}{}, err
	}
	if err := pd.report(ctx, f, req, res); err != nil {
		return struct{}{}, err
	}

	result := entity.NewReminderOutcome(res.Outcome.Status == DeliveryStatusDelivered, res.Outcome.Reason == NotificationFailureReasonNoSubscription)
	if result.IsSent() {
		// Delivered, or the fan has no push device and a retry would find none:
		// record it as sent. A failure to record is tried again, and is not a
		// reason to deliver again.
		if _, err := Transaction(ctx, f, "record sent", func(ctx context.Context) (struct{}, error) {
			return struct{}{}, uc.reminderRepo.RecordSent(ctx, in.UserID, saleID, stage)
		}); err != nil {
			return struct{}{}, err
		}
	}
	_, err = Step(ctx, f, "report the reminder", func(ctx context.Context) (struct{}, error) {
		uc.logDeliveryOutcome(ctx, in, stage, result.String())
		return struct{}{}, nil
	})
	return struct{}{}, err
}

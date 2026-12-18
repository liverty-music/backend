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
)

func TestRunDeliverReminder_Steps(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stage := entity.ReminderStageApplyClose24H

	// newRun is a fixture whose fan has the given browsers and whose flow runs
	// the sends of each, retrying a step as the runtime does.
	newRun := func(t *testing.T, endpoints ...string) (*reminderDeliveryTestDeps, *deliveryFlow) {
		t.Helper()
		d := newReminderDeliveryTestDeps(t)
		d.reminderReadable()
		d.recordsAs("notif-1")
		subs := make([]*entity.PushSubscription, 0, len(endpoints))
		for _, e := range endpoints {
			s := sub("user-001", e)
			s.ID = "sub-" + e
			subs = append(subs, s)
		}
		d.pushSubs.EXPECT().ListByUserIDs(mock.Anything, []string{"user-001"}).Return(subs, nil)
		flow := newDeliveryFlow(d.subjectFixture)
		flow.retry = true
		return d, flow
	}

	// @spec components/usecase/ticket-sale-reminder/deliver-reminder "Accepted by a device"
	t.Run("recorded as sent once a device accepts", func(t *testing.T) {
		t.Parallel()
		d, flow := newRun(t, "https://push/1")
		d.notYetSent(stage)
		d.sendAccepted("https://push/1")
		d.reminderRepo.EXPECT().RecordSent(anyCtx, "user-001", deliverySaleID, stage).Return(nil).Once()

		_, err := d.reminder.RunDeliverReminder(ctx, flow, validDueData(stage))

		require.NoError(t, err)
	})

	// @spec components/usecase/ticket-sale-reminder/deliver-reminder "No device"
	t.Run("recorded as sent when the fan has no device", func(t *testing.T) {
		t.Parallel()
		d, flow := newRun(t)
		d.notYetSent(stage)
		d.reminderRepo.EXPECT().RecordSent(anyCtx, "user-001", deliverySaleID, stage).Return(nil).Once()

		_, err := d.reminder.RunDeliverReminder(ctx, flow, validDueData(stage))

		require.NoError(t, err)
	})

	// @spec components/usecase/ticket-sale-reminder/deliver-reminder "Push fails"
	t.Run("nothing is recorded when the push fails", func(t *testing.T) {
		t.Parallel()
		d, flow := newRun(t, "https://push/1")
		d.notYetSent(stage)
		d.sendFails("https://push/1", apperr.New(codes.Internal, "keys unusable"))

		_, err := d.reminder.RunDeliverReminder(ctx, flow, validDueData(stage))

		require.NoError(t, err)
		d.reminderRepo.AssertNotCalled(t, "RecordSent", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	})

	// @spec components/usecase/ticket-sale-reminder/deliver-reminder "Recording fails after delivery"
	t.Run("a failed recording is tried again without delivering again", func(t *testing.T) {
		t.Parallel()
		d, flow := newRun(t, "https://push/1")
		d.notYetSent(stage)
		d.sendAccepted("https://push/1")
		d.reminderRepo.EXPECT().RecordSent(anyCtx, "user-001", deliverySaleID, stage).Return(apperr.New(codes.Unavailable, "db down")).Once()
		d.reminderRepo.EXPECT().RecordSent(anyCtx, "user-001", deliverySaleID, stage).Return(nil).Once()

		_, err := d.reminder.RunDeliverReminder(ctx, flow, validDueData(stage))

		require.NoError(t, err, "the sender is expected once: a second send would fail the mock")
	})

	// @spec components/usecase/ticket-sale-reminder/deliver-reminder "Check fails"
	t.Run("a check that fails for a moment is tried again", func(t *testing.T) {
		t.Parallel()
		d, flow := newRun(t, "https://push/1")
		d.reminderRepo.EXPECT().AlreadySent(anyCtx, "user-001", deliverySaleID, stage).Return(false, apperr.New(codes.Unavailable, "db down")).Once()
		d.reminderRepo.EXPECT().AlreadySent(anyCtx, "user-001", deliverySaleID, stage).Return(false, nil).Once()
		d.sendAccepted("https://push/1")
		d.reminderRepo.EXPECT().RecordSent(anyCtx, "user-001", deliverySaleID, stage).Return(nil).Once()

		_, err := d.reminder.RunDeliverReminder(ctx, flow, validDueData(stage))

		require.NoError(t, err)
	})

	// @spec components/usecase/ticket-sale-reminder/deliver-reminder "Repeated request"
	t.Run("a reminder already sent delivers nothing", func(t *testing.T) {
		t.Parallel()
		d := newReminderDeliveryTestDeps(t)
		d.reminderRepo.EXPECT().AlreadySent(anyCtx, "user-001", deliverySaleID, stage).Return(true, nil).Once()

		_, err := d.reminder.RunDeliverReminder(ctx, newDeliveryFlow(d.subjectFixture), validDueData(stage))

		require.NoError(t, err)
		d.notifs.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
	})

	// @spec components/usecase/ticket-sale-reminder/deliver-reminder "Empty request"
	t.Run("a request without a linked event is ignored", func(t *testing.T) {
		t.Parallel()
		d := newReminderDeliveryTestDeps(t)
		d.notYetSent(stage)
		data := validDueData(stage)
		data.LinkEventID = ""

		_, err := d.reminder.RunDeliverReminder(ctx, newDeliveryFlow(d.subjectFixture), data)

		require.NoError(t, err)
		d.notifs.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
		assert.Empty(t, d.starts())
	})

	t.Run("the sends end by the expiry of the stage", func(t *testing.T) {
		t.Parallel()
		d, flow := newRun(t, "https://push/1")
		d.notYetSent(stage)
		d.sendAccepted("https://push/1")
		d.reminderRepo.EXPECT().RecordSent(anyCtx, "user-001", deliverySaleID, stage).Return(nil).Once()
		data := validDueData(stage)
		data.ExpireTime = time.Date(2026, 10, 22, 23, 59, 0, 0, time.UTC)

		_, err := d.reminder.RunDeliverReminder(ctx, flow, data)

		require.NoError(t, err)
		require.Len(t, flow.starts, 1)
		assert.Equal(t, data.ExpireTime, flow.starts[0].options.Deadline, "a stale reminder is not sent after the sale opened")
	})
}

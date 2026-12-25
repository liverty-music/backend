package usecase_test

import (
	"context"
	"errors"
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

// reminderDeliveryTestDeps holds the dependencies of the
// TicketSaleReminderDeliveryUseCase tests. They mock the entity ports and read
// the message the real rendering produces.
type reminderDeliveryTestDeps struct {
	*subjectFixture
	reminderRepo *entitymocks.MockTicketSaleReminderRepository
	reminder     usecase.TicketSaleReminderDeliveryUseCase
}

// deliverySaleID is the TicketSale every delivery test reminds of.
const deliverySaleID entity.TicketSaleID = "sale-001"

// deliveryEventID is the fan's linked event in every delivery test.
const deliveryEventID = "event-001"

func newReminderDeliveryTestDeps(t *testing.T) *reminderDeliveryTestDeps {
	t.Helper()
	f := newSubjectFixture(t)
	d := &reminderDeliveryTestDeps{subjectFixture: f, reminderRepo: entitymocks.NewMockTicketSaleReminderRepository(t)}
	d.reminder = usecase.NewTicketSaleReminderDeliveryUseCase(
		d.reminderRepo,
		f.notifs,
		f.pushSubs,
		f.subjects(),
		f.workflows,
		anyPushMetrics(t),
		newTestLogger(t),
	)
	return d
}

// reminderReadable makes user-001 (Japanese), the sale and the linked event
// readable.
func (d *reminderDeliveryTestDeps) reminderReadable() {
	d.fanReadable(renderedFan("user-001", "ja"))
	d.ticketSales.EXPECT().Get(mock.Anything, deliverySaleID).Return(&entity.TicketSale{
		ID: deliverySaleID, Method: entity.TicketSaleMethodLottery,
		SaleStartTime: time.Date(2026, 10, 5, 18, 0, 0, 0, tsJST),
		SaleEndTime:   time.Date(2026, 10, 22, 23, 59, 0, 0, tsJST),
	}, nil).Maybe()
	d.concertsReadable(renderedConcert(deliveryEventID))
}

// notYetSent makes the sent-log hold no record of the stage.
func (d *reminderDeliveryTestDeps) notYetSent(stage entity.ReminderStage) {
	d.reminderRepo.EXPECT().AlreadySent(anyCtx, "user-001", deliverySaleID, stage).Return(false, nil)
}

// validDueData builds the due reminder of the given stage for user-001.
func validDueData(stage entity.ReminderStage) entity.TicketSaleReminderDueData {
	return entity.TicketSaleReminderDueData{
		UserID:       "user-001",
		TicketSaleID: string(deliverySaleID),
		Stage:        int16(stage),
		LinkEventID:  deliveryEventID,
	}
}

// run runs the deliver-reminder workflow for data and the sends it starts.
func (d *reminderDeliveryTestDeps) run(data entity.TicketSaleReminderDueData) error {
	_, err := d.reminder.RunDeliverReminder(context.Background(), newDeliveryFlow(d.subjectFixture), data)
	return err
}

// TestRunDeliverReminder_DeliveryErrorReturnsErr verifies that a failure to record
// the Notification fails the workflow so the request runs again, with nothing
// recorded as sent.
func TestRunDeliverReminder_DeliveryErrorReturnsErr(t *testing.T) {
	t.Parallel()

	d := newReminderDeliveryTestDeps(t)
	d.notYetSent(entity.ReminderStageApplyOpen)
	d.reminderReadable()
	d.notifs.EXPECT().Create(anyCtx, mock.Anything).Return(errors.New("record creation failed"))

	err := d.run(validDueData(entity.ReminderStageApplyOpen))

	require.Error(t, err)
	d.reminderRepo.AssertNotCalled(t, "RecordSent", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

// TestRunDeliverReminder_DeliversTheRequestedReminder verifies that the
// deliver-reminder workflow the scan starts delivers that fan's reminder for
// the sale and stage.
//
// @spec components/usecase/ticket-sale-reminder/deliver-reminder "Reminder requested"
// @spec components/usecase/ticket-sale-reminder/deliver-reminder "Delivered to a device"
func TestRunDeliverReminder_DeliversTheRequestedReminder(t *testing.T) {
	t.Parallel()

	d := newReminderDeliveryTestDeps(t)
	d.notYetSent(entity.ReminderStageApplyClose24H)
	d.reminderReadable()
	stored := d.recordsAs("notif-1")
	d.browsers("user-001", "https://push/1")
	d.sendAccepted("https://push/1")
	d.reminderRepo.EXPECT().
		RecordSent(anyCtx, "user-001", deliverySaleID, entity.ReminderStageApplyClose24H).
		Return(nil).
		Once()

	err := d.run(validDueData(entity.ReminderStageApplyClose24H))

	require.NoError(t, err)
	assert.Equal(t, "user-001", stored.UserID)
	assert.Equal(t, entity.NotificationTypeSalesReminder, stored.Type)
	assert.Equal(t, entity.NotificationSubject{
		TicketSaleID: string(deliverySaleID), Stage: entity.ReminderStageApplyClose24H, EventID: deliveryEventID,
	}, stored.Subject)
}

// A sale deleted before delivery records and sends nothing and stays out of the
// sent-log, without failing the request.
func TestRunDeliverReminder_SubjectDeleted(t *testing.T) {
	t.Parallel()

	d := newReminderDeliveryTestDeps(t)
	d.notYetSent(entity.ReminderStageApplyOpen)
	d.fanReadable(renderedFan("user-001", "ja"))
	d.ticketSales.EXPECT().Get(mock.Anything, deliverySaleID).Return(nil, apperr.New(codes.NotFound, "sale not found")).Once()

	err := d.run(validDueData(entity.ReminderStageApplyOpen))

	require.NoError(t, err)
	d.notifs.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
	d.reminderRepo.AssertNotCalled(t, "RecordSent", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

// TestRunDeliverReminder_MessageNamesSaleAndMilestone verifies that the issued
// sales_reminder message data names the TicketSale and the milestone, next to
// the notification id and type the delivery adds.
//
// @spec components/usecase/ticket-sale-reminder/deliver-reminder "Apply-close reminder"
func TestRunDeliverReminder_MessageNamesSaleAndMilestone(t *testing.T) {
	t.Parallel()

	d := newReminderDeliveryTestDeps(t)
	d.notYetSent(entity.ReminderStageApplyClose24H)
	d.reminderReadable()
	d.recordsAs("id-milestone")
	d.browsers("user-001", "https://push/1")
	pushed := d.capturePushes(1)
	d.reminderRepo.EXPECT().
		RecordSent(anyCtx, "user-001", deliverySaleID, entity.ReminderStageApplyClose24H).
		Return(nil)

	err := d.run(validDueData(entity.ReminderStageApplyClose24H))
	require.NoError(t, err)

	require.Len(t, *pushed, 1)
	assert.Equal(t, map[string]string{
		"url":             "/concerts/" + deliveryEventID,
		"notification_id": "id-milestone",
		"type":            "sales_reminder",
		"ticket_sale_id":  string(deliverySaleID),
		"milestone":       "apply_close_24h",
	}, decodeMessage(t, (*pushed)[0].raw).Data)
}

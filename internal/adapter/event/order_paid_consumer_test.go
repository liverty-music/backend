package event_test

import (
	"context"
	"errors"
	"testing"
	"time"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// orderPaid is what the receivers read from paidOrder: the event is the one
// of its TicketStock.
var orderPaid = entity.OrderPaidData{
	OrderID: "order-1", UserID: "fan-1", EventID: "event-1", TicketCount: 2,
	Amount: 6000, Currency: "JPY",
}

// paidOrder is the ORDER.paid announcement of orderPaid.
func paidOrder() *entityv1.Order {
	return &entityv1.Order{
		Id:            &entityv1.OrderId{Value: orderPaid.OrderID},
		UserId:        &entityv1.UserId{Value: orderPaid.UserID},
		TicketStockId: &entityv1.TicketStockId{Value: "stock-1"},
		TicketCount:   int32(orderPaid.TicketCount),
		Amount:        orderPaid.Amount,
		Currency:      orderPaid.Currency,
	}
}

func makeOrderPaidMsg(t *testing.T) entity.Announcement {
	t.Helper()
	return makeAnnouncementMsg(t, "announcement-1", "", paidOrder())
}

func TestOrderPaidConsumer(t *testing.T) {
	t.Parallel()

	t.Run("sends the confirmation of the announced Order with the event of its TicketStock", func(t *testing.T) {
		t.Parallel()
		notifications := ucmocks.NewMockNotificationUseCase(t)
		notifications.EXPECT().SendOrderConfirmation(anyCtx, orderPaid).Return(nil).Once()
		consumer := event.NewOrderPaidConsumer(notifications, ucmocks.NewMockTicketJourneyUseCase(t), stubStocks{}, newTestLogger(t))

		assert.NoError(t, consumer.HandleSendOrderConfirmation(context.Background(), makeOrderPaidMsg(t)))
	})

	t.Run("a failed confirmation is returned for redelivery", func(t *testing.T) {
		t.Parallel()
		notifications := ucmocks.NewMockNotificationUseCase(t)
		consumer := event.NewOrderPaidConsumer(notifications, ucmocks.NewMockTicketJourneyUseCase(t), stubStocks{}, newTestLogger(t))
		notifications.EXPECT().SendOrderConfirmation(anyCtx, orderPaid).Return(errors.New("postmark down"))

		assert.Error(t, consumer.HandleSendOrderConfirmation(context.Background(), makeOrderPaidMsg(t)))
	})

	t.Run("marks the fan's journey for the event of its TicketStock paid", func(t *testing.T) {
		t.Parallel()
		journeys := ucmocks.NewMockTicketJourneyUseCase(t)
		journeys.EXPECT().MarkPaid(anyCtx, orderPaid).Return(nil).Once()
		consumer := event.NewOrderPaidConsumer(ucmocks.NewMockNotificationUseCase(t), journeys, stubStocks{}, newTestLogger(t))

		assert.NoError(t, consumer.HandleMarkPaid(context.Background(), makeOrderPaidMsg(t)))
	})

	t.Run("an Order without a TicketStock is an error", func(t *testing.T) {
		t.Parallel()
		// @spec components/infrastructure/backend/process/event-delivery "Announcement that cannot be read"
		// The failure is not Unavailable, so the router retries it and then
		// sets the announcement aside (TestRouter_SetsAsideWhatCannotBeRead).
		consumer := event.NewOrderPaidConsumer(ucmocks.NewMockNotificationUseCase(t), ucmocks.NewMockTicketJourneyUseCase(t), stubStocks{}, newTestLogger(t))
		order := paidOrder()
		order.TicketStockId = nil

		assert.Error(t, consumer.HandleMarkPaid(context.Background(), makeAnnouncementMsg(t, "announcement-1", "", order)))
	})

	t.Run("a malformed message is an error", func(t *testing.T) {
		t.Parallel()
		// @spec components/infrastructure/backend/process/event-delivery "Announcement that cannot be read"
		consumer := event.NewOrderPaidConsumer(ucmocks.NewMockNotificationUseCase(t), ucmocks.NewMockTicketJourneyUseCase(t), stubStocks{}, newTestLogger(t))

		assert.Error(t, consumer.HandleMarkPaid(context.Background(), malformedMsg()))
		err := consumer.HandleSendOrderConfirmation(context.Background(), malformedMsg())
		assert.Error(t, err)
		assert.NotErrorIs(t, err, apperr.ErrUnavailable, "it is not delivered again but set aside")
	})
}

// TestOrderPaidConsumer_Redelivery delivers the same ORDER.paid twice through
// both receivers with the real use cases. The confirmation receiver starts the
// send-order-confirmation workflow under the Order's name both times, so the
// runtime runs it once and one email goes out; the journey upsert is
// idempotent and stays Paid.
func TestOrderPaidConsumer_Redelivery(t *testing.T) {
	t.Parallel()
	logger := newTestLogger(t)

	users := entitymocks.NewMockUserRepository(t)
	users.EXPECT().Get(mock.Anything, "fan-1").Return(&entity.User{ID: "fan-1", Email: "fan@example.com"}, nil)
	// The workflow is started under the Order's name both times.
	workflows := ucmocks.NewMockWorkflows(t)
	workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSendOrderConfirmation, "send-order-confirmation:order-1",
		usecase.OrderConfirmationRequest{OrderID: "order-1", UserID: "fan-1", EventID: "event-1", TicketCount: 2}, mock.Anything).Return(nil).Twice()

	notificationUC := usecase.NewNotificationUseCase(entitymocks.NewMockNotificationRepository(t), entitymocks.NewMockPushSubscriptionRepository(t),
		entitymocks.NewMockPushNotificationSender(t), workflows, anyPushMetrics(t), logger,
		usecase.OrderConfirmationDeps{Now: time.Now, TimeZone: time.UTC}, usecase.NewConcertsDeps{}, usecase.SubjectDeps{Now: time.Now})
	journeys := entitymocks.NewMockTicketJourneyRepository(t)
	paid := &entity.TicketJourney{UserID: "fan-1", EventID: "event-1", Status: entity.TicketJourneyStatusPaid, StatusSetBy: entity.TicketJourneySetByPlatform}
	journeys.EXPECT().Upsert(mock.Anything, paid).Return(nil).Twice()
	// fan-1 has no home (the users mock above), so MarkPaid raises no hype.
	journeyUC := usecase.NewTicketJourneyUseCase(journeys, users, entitymocks.NewMockConcertRepository(t),
		entitymocks.NewMockFollowRepository(t), entitymocks.NewMockLotteryEntryRepository(t),
		entitymocks.NewMockOrderRepository(t), entitymocks.NewMockTicketStockRepository(t), attempts{}, logger)
	consumer := event.NewOrderPaidConsumer(notificationUC, journeyUC, stubStocks{}, logger)

	for range 2 {
		require.NoError(t, consumer.HandleSendOrderConfirmation(context.Background(), makeOrderPaidMsg(t)))
		require.NoError(t, consumer.HandleMarkPaid(context.Background(), makeOrderPaidMsg(t)))
	}
}

// @spec components/infrastructure/backend/process/event-delivery "Database unreachable for an hour"
// While the database cannot be reached, starting the confirmation fails with
// Unavailable, which the router delivers again a minute later
// (TestRedeliverLater); once the database answers, the delivery starts the
// workflow under the Order's name and one confirmation email is sent.
func TestOrderPaidConsumer_DatabaseUnreachable(t *testing.T) {
	t.Parallel()
	users := entitymocks.NewMockUserRepository(t)
	workflows := ucmocks.NewMockWorkflows(t)
	request := usecase.OrderConfirmationRequest{OrderID: "order-1", UserID: "fan-1", EventID: "event-1", TicketCount: 2}
	const hourOfDeliveries = 60 // one a minute for an hour
	workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSendOrderConfirmation, "send-order-confirmation:order-1", request, mock.Anything).
		Return(apperr.New(codes.Unavailable, "database unreachable")).Times(hourOfDeliveries)
	workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSendOrderConfirmation, "send-order-confirmation:order-1", request, mock.Anything).
		Return(nil).Once()
	notificationUC := usecase.NewNotificationUseCase(entitymocks.NewMockNotificationRepository(t), entitymocks.NewMockPushSubscriptionRepository(t),
		entitymocks.NewMockPushNotificationSender(t), workflows, anyPushMetrics(t), newTestLogger(t),
		usecase.OrderConfirmationDeps{Now: time.Now, TimeZone: time.UTC, Users: users}, usecase.NewConcertsDeps{}, usecase.SubjectDeps{Now: time.Now})
	consumer := event.NewOrderPaidConsumer(notificationUC, ucmocks.NewMockTicketJourneyUseCase(t), stubStocks{}, newTestLogger(t))

	for range hourOfDeliveries {
		err := consumer.HandleSendOrderConfirmation(context.Background(), makeOrderPaidMsg(t))
		require.ErrorIs(t, err, apperr.ErrUnavailable, "the delivery fails for the moment, so the router delivers it again")
	}

	assert.NoError(t, consumer.HandleSendOrderConfirmation(context.Background(), makeOrderPaidMsg(t)), "the workflow starts once the database answers")
}

// anyPushMetrics returns a PushMetrics mock that accepts every recording.
func anyPushMetrics(t *testing.T) *ucmocks.MockPushMetrics {
	t.Helper()
	m := ucmocks.NewMockPushMetrics(t)
	m.EXPECT().RecordPushSend(mock.Anything, mock.Anything).Maybe()
	m.EXPECT().RecordDeliveryOutcome(mock.Anything, mock.Anything, mock.Anything).Maybe()
	return m
}

// stubStocks returns every TicketStock as one of event-1.
type stubStocks struct{}

func (stubStocks) Get(_ context.Context, id entity.TicketStockID, _ time.Time) (*entity.TicketStock, error) {
	return &entity.TicketStock{ID: id, EventID: "event-1"}, nil
}

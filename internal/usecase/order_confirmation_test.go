package usecase_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// concertReader returns a ConcertsByIDsReader that reads concert for any ids.
func concertReader(t *testing.T, concert *entity.Concert) *ucmocks.MockConcertsByIDsReader {
	t.Helper()
	concerts := ucmocks.NewMockConcertsByIDsReader(t)
	concerts.EXPECT().ListByIDs(mock.Anything, mock.Anything).Return([]*entity.Concert{concert}, nil).Maybe()
	return concerts
}

// confirmationFixture holds the mocks of SendOrderConfirmation under test.
type confirmationFixture struct {
	orders     *entitymocks.MockOrderRepository
	users      *entitymocks.MockUserRepository
	organizers *entitymocks.MockOrganizerRepository
	mailer     *entitymocks.MockOrderMailer
	notifs     *entitymocks.MockNotificationRepository
	pushSubs   *entitymocks.MockPushSubscriptionRepository
	sender     *entitymocks.MockPushNotificationSender
	publisher  *ucmocks.MockWorkflows
	email      *emailDeps
	uc         usecase.NotificationUseCase
}

// confirmNow is the time the confirmation tests' clock reads.
var confirmNow = time.Date(2026, 11, 5, 9, 21, 0, 0, time.UTC)

func newConfirmationFixture(t *testing.T) *confirmationFixture {
	t.Helper()
	f := &confirmationFixture{
		orders:     entitymocks.NewMockOrderRepository(t),
		users:      entitymocks.NewMockUserRepository(t),
		organizers: entitymocks.NewMockOrganizerRepository(t),
		mailer:     entitymocks.NewMockOrderMailer(t),
		notifs:     entitymocks.NewMockNotificationRepository(t),
		pushSubs:   entitymocks.NewMockPushSubscriptionRepository(t),
		sender:     entitymocks.NewMockPushNotificationSender(t),
		publisher:  ucmocks.NewMockWorkflows(t),
		email:      newEmailDeps(t),
	}
	start := time.Date(2026, 11, 20, 19, 0, 0, 0, tsJST)
	open := time.Date(2026, 11, 20, 18, 0, 0, 0, tsJST)
	concert := &entity.Concert{
		ID: "event-1", LocalDate: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC),
		StartTime: tod(start), OpenTime: tod(open), Venue: &entity.Venue{Name: "Zepp Shinjuku"},
		Series: &entity.Series{Title: "Liverty Live 2026"},
	}
	f.uc = usecase.NewNotificationUseCase(f.notifs, f.pushSubs, f.sender, f.publisher, anyPushMetrics(t), newTestLogger(t),
		usecase.OrderConfirmationDeps{
			Now:            func() time.Time { return confirmNow },
			Orders:         f.orders,
			Users:          f.users,
			Concerts:       concertReader(t, concert),
			EventOrganizer: eventOrganizer(t, "org-1"),
			Organizers:     f.organizers,
			Mailer:         f.mailer,
			Email:          f.email.uc,
			TimeZone:       tsJST,
		}, usecase.NewConcertsDeps{}, usecase.SubjectDeps{Now: time.Now})
	f.organizers.EXPECT().Get(mock.Anything, "org-1").Return(&entity.Organizer{ID: "org-1", BusinessDetails: &entity.BusinessDetails{
		LegalName: "株式会社リバティ", RepresentativeName: "代表 太郎", BusinessAddress: "東京都渋谷区1-2-3",
		BusinessPhoneNumber: "+81312345678", ContactEmail: "contact@example.com",
	}}, nil).Maybe()
	return f
}

// paidOrder is order-1: 2 tickets for 6000 yen on a Visa ending 4242.
func confirmedOrder(source string) (*entity.Order, entity.OrderPaidData) {
	order := &entity.Order{
		ID: "order-1", UserID: "fan-1", Amount: 6000, Currency: "JPY", Status: entity.OrderStatusPaid,
		PayTime: new(time.Date(2026, 11, 5, 9, 20, 0, 0, time.UTC)),
		Payment: entity.Payment{Provider: entity.PaymentProviderStripe, ProviderPaymentID: "pi_1", CardBrand: "visa", CardLast4: "4242"},
	}
	data := entity.OrderPaidData{OrderID: "order-1", UserID: "fan-1", EventID: "event-1", TicketCount: 2, Amount: 6000, Currency: "JPY"}
	switch source {
	case "lottery":
		order.LotteryEntryID, data.LotteryEntryID = "entry-1", "entry-1"
	case "resale":
		order.ResaleEntryID = "resale-entry-1"
	default:
		order.CheckoutID, data.CheckoutID = "checkout-1", "checkout-1"
	}
	return order, data
}

// run runs the send-order-confirmation workflow of the paid Order in flow.
func (f *confirmationFixture) run(flow usecase.Flow, data entity.OrderPaidData) error {
	_, err := f.uc.RunSendOrderConfirmation(context.Background(), flow, usecase.OrderConfirmationRequest{
		OrderID: string(data.OrderID), UserID: data.UserID, EventID: data.EventID, TicketCount: data.TicketCount,
	})
	return err
}

// sends expects the Email of the confirmation, a mail service that has no
// message for it, and the send, which calls then with the message.
func (f *confirmationFixture) sends(then func(entity.OrderConfirmationEmail) (string, error)) {
	f.email.creates(entity.EmailKindOrderConfirmation, "email-1")
	f.email.notFound("email-1")
	f.mailer.EXPECT().SendConfirmationEmail(mock.Anything, "email-1", entity.OrderID("order-1"), "fan@example.com", mock.Anything).
		RunAndReturn(func(_ context.Context, _ string, _ entity.OrderID, _ string, m entity.OrderConfirmationEmail) (string, error) {
			return then(m)
		}).Once()
}

// orderPushOf returns the one push of the type the workflow started for fan-1,
// named after the type and the Order, whose subject is the Order.
func orderPushOf(t *testing.T, flow *inlineFlow, typ entity.NotificationType) usecase.DeliverRequest {
	t.Helper()
	want := usecase.DeliverRequest{UserID: "fan-1", Type: typ, Subject: entity.NotificationSubject{OrderID: "order-1"}}
	require.Len(t, flow.starts, 1, "one push")
	assert.Equal(t, usecase.WorkflowDeliverNotification, flow.starts[0].workflow)
	assert.Equal(t, "deliver:"+string(typ)+":order-1", flow.starts[0].id)
	assert.Equal(t, want, flow.starts[0].input)
	return want
}

// fan expects the Order and its user to be read.
func (f *confirmationFixture) fan(order *entity.Order, language string) {
	f.orders.EXPECT().Get(mock.Anything, entity.OrderID("order-1")).Return(order, nil)
	f.users.EXPECT().Get(mock.Anything, "fan-1").Return(&entity.User{ID: "fan-1", Email: "fan@example.com", PreferredLanguage: language}, nil)
}

// plainSend is a send that the mail service accepts and nobody reads.
func plainSend(entity.OrderConfirmationEmail) (string, error) { return "msg-1", nil }

// pushedFor runs the real Deliver of a started win notification for a fan with
// the language and returns the message the browser receives.
func pushedFor(t *testing.T, req usecase.DeliverRequest, order *entity.Order, language string) *entity.NotificationPayload {
	t.Helper()
	r := newSubjectFixture(t)
	r.fanReadable(renderedFan(req.UserID, language))
	r.orderReadable(order, "event-1")
	r.concertsReadable(renderedConcert("event-1"))
	return r.push(t, req)
}

func TestNotificationUseCase_SendOrderConfirmation(t *testing.T) {
	t.Parallel()

	t.Run("checkout paid", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-order-confirmation "Checkout paid"
		// @spec components/usecase/notification/send-order-confirmation "Fan allowed notifications"
		f := newConfirmationFixture(t)
		order, data := confirmedOrder("checkout")
		f.fan(order, "ja")
		var mail entity.OrderConfirmationEmail
		f.sends(func(m entity.OrderConfirmationEmail) (string, error) {
			mail = m
			return "msg-1", nil
		})
		flow := &inlineFlow{}

		require.NoError(t, f.run(flow, data))

		assert.Empty(t, flow.starts, "an Order of a Checkout is not pushed")
		for _, want := range []string{
			"Liverty Live 2026", "2026/11/20(金)", "開場 18:00", "開演 19:00", "Zepp Shinjuku",
			"枚数: 2枚", "6,000円（税込）", "VISA 末尾4242", "2026/11/05 18:20",
			"株式会社リバティ", "代表 太郎", "東京都渋谷区1-2-3", "+81312345678", "contact@example.com",
			"転売", "キャンセル・返金はできません", "「チケット」画面",
		} {
			assert.Contains(t, mail.TextBody, want)
		}
		assert.Contains(t, mail.Subject, "ご購入が完了しました")
	})

	t.Run("lottery win", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-order-confirmation "Lottery win"
		f := newConfirmationFixture(t)
		order, data := confirmedOrder("lottery")
		f.fan(order, "en")
		var mail entity.OrderConfirmationEmail
		f.sends(func(m entity.OrderConfirmationEmail) (string, error) {
			mail = m
			return "msg-1", nil
		})
		flow := &inlineFlow{}

		require.NoError(t, f.run(flow, data))

		orderPushOf(t, flow, entity.NotificationTypeLotteryWin)
		assert.True(t, strings.HasPrefix(mail.TextBody, "Congratulations! Your lottery entry won"), "the email first says the entry won")
		assert.Contains(t, mail.Subject, "won the ticket lottery")
		assert.Contains(t, mail.TextBody, "JPY 6,000 (tax included)")
		assert.Contains(t, mail.TextBody, "Resale of these tickets without the organizer's consent is prohibited")
	})

	t.Run("lottery win in Japanese", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-order-confirmation "Lottery win"
		f := newConfirmationFixture(t)
		order, data := confirmedOrder("lottery")
		f.fan(order, "ja")
		var mail entity.OrderConfirmationEmail
		f.sends(func(m entity.OrderConfirmationEmail) (string, error) {
			mail = m
			return "msg-1", nil
		})

		require.NoError(t, f.run(&inlineFlow{}, data))

		assert.True(t, strings.HasPrefix(mail.TextBody, "おめでとうございます。抽選に当選し"), "the email first says the entry won")
		assert.Contains(t, mail.Subject, "当選しました")
		assert.Contains(t, mail.TextBody, "6,000円（税込）")
	})

	t.Run("lottery winner allowed notifications", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-order-confirmation "Lottery winner allowed notifications"
		// @spec components/usecase/notification/deliver "Purchase notification requested"
		f := newConfirmationFixture(t)
		order, data := confirmedOrder("lottery")
		f.fan(order, "ja")
		f.sends(plainSend)
		flow := &inlineFlow{}

		require.NoError(t, f.run(flow, data))

		started := orderPushOf(t, flow, entity.NotificationTypeLotteryWin)
		msg := pushedFor(t, started, order, "ja")
		assert.Equal(t, "Vaundy", msg.Title)
		assert.Equal(t, "/tickets", msg.Data[entity.NotificationDataKeyURL], "it opens the Tickets screen")
	})

	t.Run("official resale winner allowed notifications", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-order-confirmation "Official resale winner allowed notifications"
		f := newConfirmationFixture(t)
		order, data := confirmedOrder("resale")
		f.fan(order, "ja")
		f.sends(plainSend)
		flow := &inlineFlow{}

		require.NoError(t, f.run(flow, data))

		started := orderPushOf(t, flow, entity.NotificationTypeResaleWin)
		msg := pushedFor(t, started, order, "ja")
		assert.Equal(t, "Vaundy", msg.Title)
		assert.Equal(t, "/tickets", msg.Data[entity.NotificationDataKeyURL], "it opens the Tickets screen")
		assert.Equal(t, "resale_win", msg.Data[entity.NotificationDataKeyType])
	})

	t.Run("an order with a send time sends no email", func(t *testing.T) {
		t.Parallel()
		// An Order confirmed under the old path carries its send time, so a
		// run started after the change sends nothing.
		f := newConfirmationFixture(t)
		order, data := confirmedOrder("checkout")
		order.ConfirmationSendTime = new(confirmNow)
		f.orders.EXPECT().Get(mock.Anything, entity.OrderID("order-1")).Return(order, nil)
		f.users.EXPECT().Get(mock.Anything, "fan-1").Return(&entity.User{ID: "fan-1", Email: "fan@example.com"}, nil).Maybe()

		require.NoError(t, f.run(&inlineFlow{}, data))

		f.mailer.AssertNotCalled(t, "SendConfirmationEmail", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("both runs name the same push workflow", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-order-confirmation "Paid announcement delivered twice"
		// Both runs name the same push workflow, which the runtime starts once.
		f := newConfirmationFixture(t)
		order, data := confirmedOrder("lottery")
		var sent *time.Time
		f.orders.EXPECT().Get(mock.Anything, entity.OrderID("order-1")).
			RunAndReturn(func(context.Context, entity.OrderID) (*entity.Order, error) {
				read := *order
				read.ConfirmationSendTime = sent
				return &read, nil
			}).Twice()
		f.users.EXPECT().Get(mock.Anything, "fan-1").Return(&entity.User{ID: "fan-1", Email: "fan@example.com"}, nil).Twice()
		f.sends(plainSend)
		first, second := &inlineFlow{}, &inlineFlow{}

		require.NoError(t, f.run(first, data))
		sent = new(confirmNow)
		require.NoError(t, f.run(second, data))

		f.mailer.AssertNumberOfCalls(t, "SendConfirmationEmail", 1)
		orderPushOf(t, first, entity.NotificationTypeLotteryWin)
		orderPushOf(t, second, entity.NotificationTypeLotteryWin)
	})

	t.Run("mail unavailable", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-order-confirmation "Mail unavailable"
		// The send step fails and starts no push; the runtime tries it again,
		// and the next try sends the email.
		f := newConfirmationFixture(t)
		order, data := confirmedOrder("lottery")
		f.fan(order, "ja")
		f.email.creates(entity.EmailKindOrderConfirmation, "email-1")
		f.email.finder.EXPECT().Find(mock.Anything, "email-1").Return("", false, nil).Twice()
		f.mailer.EXPECT().SendConfirmationEmail(mock.Anything, "email-1", entity.OrderID("order-1"), "fan@example.com", mock.Anything).
			Return("", apperr.New(apperr.ErrUnavailable.Code, "postmark down")).Once()
		f.mailer.EXPECT().SendConfirmationEmail(mock.Anything, "email-1", entity.OrderID("order-1"), "fan@example.com", mock.Anything).
			Return("msg-1", nil).Once()
		flow := &retryingFlow{}

		require.NoError(t, f.run(flow, data))

		assert.Equal(t, 2, flow.tries, "the send step was tried again")
		orderPushOf(t, &flow.inlineFlow, entity.NotificationTypeLotteryWin)
	})

	t.Run("the confirmation was sent before send times stopped being written", func(t *testing.T) {
		t.Parallel()
		f := newConfirmationFixture(t)
		order, data := confirmedOrder("lottery")
		order.ConfirmationSendTime = new(confirmNow.Add(-time.Hour))
		f.fan(order, "ja")
		flow := &inlineFlow{}

		require.NoError(t, f.run(flow, data))

		f.mailer.AssertNotCalled(t, "SendConfirmationEmail", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		orderPushOf(t, flow, entity.NotificationTypeLotteryWin)
	})

	t.Run("SendOrderConfirmation starts the workflow named after the Order", func(t *testing.T) {
		t.Parallel()
		f := newConfirmationFixture(t)
		_, data := confirmedOrder("checkout")
		f.publisher.EXPECT().Start(mock.Anything, usecase.WorkflowSendOrderConfirmation, "send-order-confirmation:order-1",
			usecase.OrderConfirmationRequest{OrderID: "order-1", UserID: "fan-1", EventID: "event-1", TicketCount: 2}, mock.Anything).Return(nil).Twice()

		// @spec components/usecase/notification/send-order-confirmation "Order announced twice"
		// Both deliveries start the same named workflow, which the runtime
		// runs once.
		require.NoError(t, f.uc.SendOrderConfirmation(context.Background(), data))
		require.NoError(t, f.uc.SendOrderConfirmation(context.Background(), data))
	})
}

// TestEmailLanguageDefault checks that a fan without a language preference
// gets the Japanese email.
func TestEmailLanguageDefault(t *testing.T) {
	t.Parallel()
	f := newConfirmationFixture(t)
	order, data := confirmedOrder("checkout")
	f.fan(order, "")
	var mail entity.OrderConfirmationEmail
	f.sends(func(m entity.OrderConfirmationEmail) (string, error) {
		mail = m
		return "msg-1", nil
	})

	require.NoError(t, f.run(&inlineFlow{}, data))

	assert.Contains(t, mail.Subject, "【Liverty Music】")
}

func TestTicketJourneyUseCase_MarkPaid(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, source string }{
		// @spec components/usecase/ticket-journey/mark-paid "Checkout paid"
		{"checkout paid", "checkout"},
		// @spec components/usecase/ticket-journey/mark-paid "Lottery win"
		{"lottery win", "lottery"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := newTicketJourneyTestDeps(t)
			_, data := confirmedOrder(tc.source)
			d.repo.EXPECT().Upsert(mock.Anything, &entity.TicketJourney{
				UserID: "fan-1", EventID: "event-1", Status: entity.TicketJourneyStatusPaid, StatusSetBy: entity.TicketJourneySetByPlatform,
			}).Return(nil).Twice()
			// The fan has no home, so no hype is raised.
			d.users.EXPECT().Get(mock.Anything, "fan-1").Return(&entity.User{ID: "fan-1"}, nil).Twice()

			// Running again leaves the journey Paid set by the platform.
			require.NoError(t, d.uc.MarkPaid(context.Background(), data))
			require.NoError(t, d.uc.MarkPaid(context.Background(), data))
		})
	}

	for _, tc := range []struct {
		name   string
		raised error
	}{
		// @spec components/usecase/ticket-journey/mark-paid "Paid for a distant concert"
		{"paid for a distant concert", nil},
		// @spec components/usecase/ticket-journey/mark-paid "Raising fails"
		{"raising fails", apperr.ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := newTicketJourneyTestDeps(t)
			data := entity.OrderPaidData{OrderID: "order-1", UserID: "user-1", EventID: "event-far"}
			d.repo.EXPECT().Upsert(mock.Anything, &entity.TicketJourney{
				UserID: "user-1", EventID: "event-far", Status: entity.TicketJourneyStatusPaid, StatusSetBy: entity.TicketJourneySetByPlatform,
			}).Return(nil).Once()
			d.expectRaiseReads(context.Background(), "event-far", raiseConcert("event-far", "artist-1"), followed("artist-1", entity.HypeNearby, entity.HypeSetByDefault))
			d.follows.EXPECT().RaiseHype(mock.Anything, "user-1", "artist-1", entity.HypeAway).Return(tc.raised == nil, tc.raised).Once()

			// A failed raise does not fail MarkPaid, so it is not run again.
			assert.NoError(t, d.uc.MarkPaid(context.Background(), data))
		})
	}

	t.Run("update fails", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/ticket-journey/mark-paid "Update fails"
		d := newTicketJourneyTestDeps(t)
		_, data := confirmedOrder("checkout")
		d.repo.EXPECT().Upsert(mock.Anything, mock.Anything).Return(apperr.ErrInternal)

		assert.ErrorIs(t, d.uc.MarkPaid(context.Background(), data), apperr.ErrInternal)
	})
}

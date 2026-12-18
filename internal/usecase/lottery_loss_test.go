package usecase_test

import (
	"context"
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

// lossFixture holds the mocks of SendLotteryLoss under test.
type lossFixture struct {
	entries   *entitymocks.MockLotteryEntryRepository
	orders    *entitymocks.MockOrderRepository
	users     *entitymocks.MockUserRepository
	stocks    *entitymocks.MockTicketStockRepository
	mailer    *entitymocks.MockLotteryLossEmailSender
	workflows *ucmocks.MockWorkflows
	uc        usecase.NotificationUseCase
	// emailSent is the entry's loss email send time, set when the send is
	// recorded; nil while none was sent.
	emailSent *time.Time
}

// lossNow is the time the loss tests' clock reads.
var lossNow = time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)

func newLossFixture(t *testing.T) *lossFixture {
	t.Helper()
	f := &lossFixture{
		entries:   entitymocks.NewMockLotteryEntryRepository(t),
		orders:    entitymocks.NewMockOrderRepository(t),
		users:     entitymocks.NewMockUserRepository(t),
		stocks:    entitymocks.NewMockTicketStockRepository(t),
		mailer:    entitymocks.NewMockLotteryLossEmailSender(t),
		workflows: ucmocks.NewMockWorkflows(t),
	}
	concert := &entity.Concert{
		ID: "event-1", LocalDate: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC),
		Venue: &entity.Venue{Name: "Zepp Shinjuku"}, Series: &entity.Series{Title: "Liverty Live 2026", OrganizerID: new("org-1")},
	}
	f.uc = usecase.NewNotificationUseCase(entitymocks.NewMockNotificationRepository(t), entitymocks.NewMockPushSubscriptionRepository(t),
		entitymocks.NewMockPushNotificationSender(t), f.workflows, anyPushMetrics(t), newTestLogger(t),
		usecase.OrderConfirmationDeps{
			Now:        func() time.Time { return lossNow },
			Orders:     f.orders,
			Users:      f.users,
			Concerts:   concertReader(t, concert),
			Entries:    f.entries,
			Stocks:     f.stocks,
			LossMailer: f.mailer,
			TimeZone:   tsJST,
		}, usecase.NewConcertsDeps{}, usecase.SubjectDeps{Now: func() time.Time { return lossNow }})
	return f
}

// lost makes entry-1 Lost with the reason, its Void Order order-1 of fan-1
// for 2 S席 tickets of stock-1 of event-1, readable.
func (f *lossFixture) lost(reason entity.LotteryEntryLostReason, language string) {
	f.entries.EXPECT().Get(mock.Anything, entity.LotteryEntryID("entry-1")).
		RunAndReturn(func(context.Context, entity.LotteryEntryID) (*entity.LotteryEntry, error) {
			return &entity.LotteryEntry{
				ID: "entry-1", OrderID: "order-1", TicketSaleID: "sale-l", State: entity.LotteryEntryStateLost, LostReason: reason,
				LossEmailSendTime: f.emailSent,
			}, nil
		}).Maybe()
	f.entries.EXPECT().MarkLossEmailSent(mock.Anything, entity.LotteryEntryID("entry-1"), lossNow).
		RunAndReturn(func(context.Context, entity.LotteryEntryID, time.Time) error {
			f.emailSent = new(lossNow)
			return nil
		}).Maybe()
	f.orders.EXPECT().Get(mock.Anything, entity.OrderID("order-1")).Return(&entity.Order{
		ID: "order-1", UserID: "fan-1", TicketStockID: "stock-1", TicketCount: 2, Status: entity.OrderStatusVoid,
	}, nil).Maybe()
	f.users.EXPECT().Get(mock.Anything, "fan-1").Return(&entity.User{ID: "fan-1", Email: "fan@example.com", PreferredLanguage: language}, nil).Maybe()
	f.stocks.EXPECT().Get(mock.Anything, entity.TicketStockID("stock-1"), lossNow).Return(&entity.TicketStock{
		ID: "stock-1", EventID: "event-1", SeatType: &entity.SeatType{Name: "S席", Price: 8000},
	}, nil).Maybe()
}

// sends records the loss email.
func (f *lossFixture) sends(mail *entity.LotteryLossEmail) {
	f.mailer.EXPECT().SendLossEmail(mock.Anything, entity.LotteryEntryID("entry-1"), "fan@example.com", mock.Anything).
		RunAndReturn(func(_ context.Context, _ entity.LotteryEntryID, _ string, m entity.LotteryLossEmail) error {
			*mail = m
			return nil
		})
}

// expectPush expects the deliver-notification workflow of one lottery_loss
// notification for fan-1, named after the entry, whose subject is the entry, and
// returns the started request.
func (f *lossFixture) expectPush() *usecase.DeliverRequest {
	var got usecase.DeliverRequest
	want := usecase.DeliverRequest{
		UserID: "fan-1", Type: entity.NotificationTypeLotteryLoss, Subject: entity.NotificationSubject{LotteryEntryID: "entry-1"},
	}
	f.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowDeliverNotification, "deliver:lottery_loss:entry-1", want, mock.Anything).
		RunAndReturn(func(_ context.Context, _, _ string, input any, _ ...usecase.StartOption) error {
			got = input.(usecase.DeliverRequest)
			return nil
		}).Once()
	return &got
}

func TestNotificationUseCase_SendLotteryLoss(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("entry not drawn", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-lottery-loss "Entry not drawn"
		f := newLossFixture(t)
		f.lost(entity.LotteryEntryLostReasonNotDrawn, "ja")
		var mail entity.LotteryLossEmail
		f.sends(&mail)
		f.expectPush()

		require.NoError(t, f.uc.SendLotteryLoss(ctx, "entry-1"))

		for _, want := range []string{"Liverty Live 2026", "2026/11/20(金)", "Zepp Shinjuku", "席種: S席", "枚数: 2枚", "落選", "請求はありません", "数日間"} {
			assert.Contains(t, mail.TextBody, want)
		}
		assert.Contains(t, mail.Subject, "抽選の結果")
	})

	t.Run("card could not be charged", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-lottery-loss "Card could not be charged"
		f := newLossFixture(t)
		f.lost(entity.LotteryEntryLostReasonCardNotCharged, "en")
		var mail entity.LotteryLossEmail
		f.sends(&mail)
		f.expectPush()

		require.NoError(t, f.uc.SendLotteryLoss(ctx, "entry-1"))

		assert.Contains(t, mail.TextBody, "Your lottery entry won, but your card could not be charged, so the win was cancelled")
		assert.Contains(t, mail.TextBody, "Your card was not charged")
		assert.Contains(t, mail.Subject, "win was cancelled")
	})

	t.Run("loss announced twice", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-lottery-loss "Loss announced twice"
		// The first run sends and records the email; the second reads the
		// recorded send time and sends nothing. The runtime runs one workflow
		// per id.
		f := newLossFixture(t)
		f.lost(entity.LotteryEntryLostReasonNotDrawn, "ja")
		emails := 0
		f.mailer.EXPECT().SendLossEmail(mock.Anything, entity.LotteryEntryID("entry-1"), "fan@example.com", mock.Anything).
			RunAndReturn(func(context.Context, entity.LotteryEntryID, string, entity.LotteryLossEmail) error {
				emails++
				return nil
			}).Once()
		pushed := map[string]bool{}
		f.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowDeliverNotification, mock.Anything, mock.Anything, mock.Anything).
			RunAndReturn(func(_ context.Context, _, id string, _ any, _ ...usecase.StartOption) error {
				pushed[id] = true
				return nil
			}).Twice()

		require.NoError(t, f.uc.SendLotteryLoss(ctx, "entry-1"))
		require.NoError(t, f.uc.SendLotteryLoss(ctx, "entry-1"))

		assert.Equal(t, 1, emails, "one email for the entry")
		assert.Len(t, pushed, 1, "one push workflow for the entry")
	})

	t.Run("mail unavailable", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-lottery-loss "Mail unavailable"
		f := newLossFixture(t)
		f.lost(entity.LotteryEntryLostReasonNotDrawn, "ja")
		f.mailer.EXPECT().SendLossEmail(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			Return(apperr.New(apperr.ErrUnavailable.Code, "postmark down"))

		err := f.uc.SendLotteryLoss(ctx, "entry-1")

		assert.ErrorIs(t, err, apperr.ErrUnavailable, "fails so the announcement is redelivered; no push yet")
		assert.Nil(t, f.emailSent, "a failed send is not recorded")
	})

	t.Run("fan allowed notifications", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-lottery-loss "Fan allowed notifications"
		// @spec components/usecase/notification/deliver "Lottery loss sent"
		f := newLossFixture(t)
		f.lost(entity.LotteryEntryLostReasonNotDrawn, "ja")
		var mail entity.LotteryLossEmail
		f.sends(&mail)
		started := f.expectPush()

		require.NoError(t, f.uc.SendLotteryLoss(ctx, "entry-1"))

		r := newSubjectFixture(t)
		r.fanReadable(renderedFan("fan-1", "ja"))
		r.lotteryEntryReadable(&entity.LotteryEntry{
			ID: "entry-1", OrderID: "order-1", State: entity.LotteryEntryStateLost, LostReason: entity.LotteryEntryLostReasonNotDrawn,
		}, "event-1")
		r.concertsReadable(renderedConcert("event-1"))
		msg := r.push(t, *started)
		assert.Equal(t, "Vaundy", msg.Title)
		assert.Equal(t, "/concerts/event-1", msg.Data[entity.NotificationDataKeyURL], "it opens the event's page")
	})

	t.Run("concert cancelled email", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-lottery-loss "Concert cancelled email"
		tests := []struct {
			lang, subject, lead, notCharged, notDrawn string
		}{
			{lang: "ja", subject: "【Liverty Music】公演中止のお知らせ", lead: "公演が中止になったため、チケット抽選のお申し込みは終了しました。",
				notCharged: "カードへの請求はありません", notDrawn: "落選"},
			{lang: "en", subject: "[Liverty Music] Your ticket lottery ended: the concert was cancelled", lead: "The concert was cancelled, so your ticket lottery entry ended.",
				notCharged: "Your card was not charged", notDrawn: "not drawn"},
		}
		for _, tt := range tests {
			t.Run(tt.lang, func(t *testing.T) {
				t.Parallel()
				f := newLossFixture(t)
				f.lost(entity.LotteryEntryLostReasonConcertCancelled, tt.lang)
				var mail entity.LotteryLossEmail
				f.sends(&mail)
				f.expectPush()

				require.NoError(t, f.uc.SendLotteryLoss(ctx, "entry-1"))

				assert.Equal(t, tt.subject, mail.Subject)
				assert.Contains(t, mail.TextBody, tt.lead)
				assert.Contains(t, mail.TextBody, tt.notCharged)
				assert.Contains(t, mail.TextBody, "Liverty Live 2026", "the rest of the email is unchanged")
				assert.NotContains(t, mail.TextBody, tt.notDrawn, "it does not say the entry was not drawn")
			})
		}
	})

	t.Run("concert cancelled push", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-lottery-loss "Concert cancelled push"
		tests := []struct{ lang, title, body string }{
			{lang: "ja", title: "Vaundy", body: "公演中止のため抽選を終了しました。【11/20】Zepp Shinjuku公演への請求はありません。"},
			{lang: "en", title: "Vaundy", body: "Concert cancelled, so your lottery entry ended. Zepp Shinjuku, Nov 20. You were not charged."},
		}
		for _, tt := range tests {
			t.Run(tt.lang, func(t *testing.T) {
				t.Parallel()
				f := newLossFixture(t)
				f.lost(entity.LotteryEntryLostReasonConcertCancelled, tt.lang)
				var mail entity.LotteryLossEmail
				f.sends(&mail)
				started := f.expectPush()

				require.NoError(t, f.uc.SendLotteryLoss(ctx, "entry-1"))

				r := newSubjectFixture(t)
				r.fanReadable(renderedFan("fan-1", tt.lang))
				r.lotteryEntryReadable(&entity.LotteryEntry{
					ID: "entry-1", OrderID: "order-1", State: entity.LotteryEntryStateLost, LostReason: entity.LotteryEntryLostReasonConcertCancelled,
				}, "event-1")
				r.concertsReadable(renderedConcert("event-1"))
				msg := r.push(t, *started)
				assert.Equal(t, tt.title, msg.Title)
				assert.Contains(t, msg.Body, tt.body)
				assert.Equal(t, "/concerts/event-1", msg.Data[entity.NotificationDataKeyURL], "it opens the event's page")
			})
		}
	})

	t.Run("entry not lost", func(t *testing.T) {
		t.Parallel()
		f := newLossFixture(t)
		f.entries.EXPECT().Get(mock.Anything, entity.LotteryEntryID("entry-1")).Return(&entity.LotteryEntry{
			ID: "entry-1", OrderID: "order-1", State: entity.LotteryEntryStateWon,
		}, nil)

		require.NoError(t, f.uc.SendLotteryLoss(ctx, "entry-1"))
	})
}

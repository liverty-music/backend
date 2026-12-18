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
	"github.com/pannpers/go-apperr/apperr/codes"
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
	email     *emailDeps
	uc        usecase.NotificationUseCase
	// emailSent is the entry's loss email send time; a test sets it to read
	// an entry whose email was sent before the send times stopped being written.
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
		email:     newEmailDeps(t),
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
			Email:      f.email.uc,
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
	f.orders.EXPECT().Get(mock.Anything, entity.OrderID("order-1")).Return(&entity.Order{
		ID: "order-1", UserID: "fan-1", TicketStockID: "stock-1", TicketCount: 2, Status: entity.OrderStatusVoid,
	}, nil).Maybe()
	f.users.EXPECT().Get(mock.Anything, "fan-1").Return(&entity.User{ID: "fan-1", Email: "fan@example.com", PreferredLanguage: language}, nil).Maybe()
	f.stocks.EXPECT().Get(mock.Anything, entity.TicketStockID("stock-1"), lossNow).Return(&entity.TicketStock{
		ID: "stock-1", EventID: "event-1", SeatType: &entity.SeatType{Name: "S席", Price: 8000},
	}, nil).Maybe()
}

// sends expects the Email of the loss email, a mail service that has no
// message for it, and the send, which records the email in mail.
func (f *lossFixture) sends(mail *entity.LotteryLossEmail) {
	f.email.creates(entity.EmailKindLotteryLoss, "email-1")
	f.email.notFound("email-1")
	f.mailer.EXPECT().SendLossEmail(mock.Anything, "email-1", entity.LotteryEntryID("entry-1"), "fan@example.com", mock.Anything).
		RunAndReturn(func(_ context.Context, _ string, _ entity.LotteryEntryID, _ string, m entity.LotteryLossEmail) (string, error) {
			*mail = m
			return "msg-1", nil
		})
}

// run runs the send-lottery-loss workflow of entry-1 in flow.
func (f *lossFixture) run(flow usecase.Flow) error {
	_, err := f.uc.RunSendLotteryLoss(context.Background(), flow, usecase.LotteryLossRequest{EntryID: "entry-1"})
	return err
}

// pushStarted returns the one lottery_loss notification the workflow started
// for fan-1, named after the entry, whose subject is the entry.
func pushStarted(t *testing.T, flow *inlineFlow) usecase.DeliverRequest {
	t.Helper()
	want := usecase.DeliverRequest{
		UserID: "fan-1", Type: entity.NotificationTypeLotteryLoss, Subject: entity.NotificationSubject{LotteryEntryID: "entry-1"},
	}
	require.Len(t, flow.starts, 1, "one push")
	assert.Equal(t, usecase.WorkflowDeliverNotification, flow.starts[0].workflow)
	assert.Equal(t, "deliver:lottery_loss:entry-1", flow.starts[0].id)
	assert.Equal(t, want, flow.starts[0].input)
	return want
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
		flow := &inlineFlow{}

		require.NoError(t, f.run(flow))
		pushStarted(t, flow)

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
		flow := &inlineFlow{}

		require.NoError(t, f.run(flow))
		pushStarted(t, flow)

		assert.Contains(t, mail.TextBody, "Your lottery entry won, but your card could not be charged, so the win was cancelled")
		assert.Contains(t, mail.TextBody, "Your card was not charged")
		assert.Contains(t, mail.Subject, "win was cancelled")
	})

	t.Run("loss announced twice", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-lottery-loss "Loss announced twice"
		// The first run sends the email; the entry then carries the email's
		// send time, so the second run, which the runtime starts only when the
		// first has ended, sends nothing. Its push has the first one's name,
		// which the runtime starts once.
		f := newLossFixture(t)
		f.lost(entity.LotteryEntryLostReasonNotDrawn, "ja")
		var mail entity.LotteryLossEmail
		f.sends(&mail)
		first, second := &inlineFlow{}, &inlineFlow{}

		require.NoError(t, f.run(first))
		f.emailSent = new(lossNow)
		require.NoError(t, f.run(second))

		f.mailer.AssertNumberOfCalls(t, "SendLossEmail", 1)
		pushStarted(t, first)
		pushStarted(t, second)
	})

	t.Run("mail unavailable", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-lottery-loss "Mail unavailable"
		f := newLossFixture(t)
		f.lost(entity.LotteryEntryLostReasonNotDrawn, "ja")
		f.email.creates(entity.EmailKindLotteryLoss, "email-1")
		f.email.notFound("email-1")
		f.mailer.EXPECT().SendLossEmail(mock.Anything, "email-1", mock.Anything, mock.Anything, mock.Anything).
			Return("", apperr.New(apperr.ErrUnavailable.Code, "postmark down"))
		flow := &inlineFlow{}

		err := f.run(flow)

		assert.ErrorIs(t, err, apperr.ErrUnavailable, "the send step fails so the runtime tries it again; no push yet")
		assert.Empty(t, flow.starts)
	})

	t.Run("read refused", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-lottery-loss "Read refused"
		f := newLossFixture(t)
		f.entries.EXPECT().Get(mock.Anything, entity.LotteryEntryID("entry-1")).Return(nil, apperr.New(codes.Internal, "read"))
		flow := &inlineFlow{}

		err := f.run(flow)

		assert.ErrorIs(t, err, apperr.ErrInternal, "it ends with the failure, which is reported for an admin")
		assert.Empty(t, flow.starts)
	})

	t.Run("mail service refuses", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-lottery-loss "Mail service refuses"
		f := newLossFixture(t)
		f.lost(entity.LotteryEntryLostReasonNotDrawn, "ja")
		f.email.creates(entity.EmailKindLotteryLoss, "email-1")
		f.email.notFound("email-1")
		f.mailer.EXPECT().SendLossEmail(mock.Anything, "email-1", mock.Anything, mock.Anything, mock.Anything).
			Return("", apperr.New(codes.InvalidArgument, "refused"))
		flow := &inlineFlow{}

		err := f.run(flow)

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		assert.Empty(t, flow.starts, "no push after a refused email")
	})

	t.Run("fan allowed notifications", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-lottery-loss "Fan allowed notifications"
		// @spec components/usecase/notification/deliver "Lottery loss sent"
		f := newLossFixture(t)
		f.lost(entity.LotteryEntryLostReasonNotDrawn, "ja")
		var mail entity.LotteryLossEmail
		f.sends(&mail)
		flow := &inlineFlow{}

		require.NoError(t, f.run(flow))
		started := pushStarted(t, flow)

		r := newSubjectFixture(t)
		r.fanReadable(renderedFan("fan-1", "ja"))
		r.lotteryEntryReadable(&entity.LotteryEntry{
			ID: "entry-1", OrderID: "order-1", State: entity.LotteryEntryStateLost, LostReason: entity.LotteryEntryLostReasonNotDrawn,
		}, "event-1")
		r.concertsReadable(renderedConcert("event-1"))
		msg := r.push(t, started)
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
				flow := &inlineFlow{}

				require.NoError(t, f.run(flow))
				pushStarted(t, flow)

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
				flow := &inlineFlow{}

				require.NoError(t, f.run(flow))
				started := pushStarted(t, flow)

				r := newSubjectFixture(t)
				r.fanReadable(renderedFan("fan-1", tt.lang))
				r.lotteryEntryReadable(&entity.LotteryEntry{
					ID: "entry-1", OrderID: "order-1", State: entity.LotteryEntryStateLost, LostReason: entity.LotteryEntryLostReasonConcertCancelled,
				}, "event-1")
				r.concertsReadable(renderedConcert("event-1"))
				msg := r.push(t, started)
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

		require.NoError(t, f.run(&inlineFlow{}))
	})

	t.Run("the loss email was sent before send times stopped being written", func(t *testing.T) {
		t.Parallel()
		f := newLossFixture(t)
		f.emailSent = new(lossNow.Add(-time.Hour))
		f.lost(entity.LotteryEntryLostReasonNotDrawn, "ja")
		flow := &inlineFlow{}

		require.NoError(t, f.run(flow))

		f.mailer.AssertNotCalled(t, "SendLossEmail", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		pushStarted(t, flow)
	})

	t.Run("SendLotteryLoss starts the workflow named after the entry", func(t *testing.T) {
		t.Parallel()
		f := newLossFixture(t)
		f.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSendLotteryLoss, "send-lottery-loss:entry-1",
			usecase.LotteryLossRequest{EntryID: "entry-1"}, mock.Anything).Return(nil).Once()

		require.NoError(t, f.uc.SendLotteryLoss(ctx, "entry-1"))
	})
}

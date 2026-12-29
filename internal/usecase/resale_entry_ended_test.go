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
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

// endedFixture holds the mocks of SendResaleEntryEnded under test.
type endedFixture struct {
	entries   *entitymocks.MockResaleEntryRepository
	users     *entitymocks.MockUserRepository
	stocks    *entitymocks.MockTicketStockRepository
	mailer    *entitymocks.MockResaleEntryEndedEmailSender
	workflows *ucmocks.MockWorkflows
	email     *emailDeps
	// language is the fan's preferred language; empty means none.
	language string
	uc       usecase.NotificationUseCase
}

// endedNow is the time the ended-message tests' clock reads.
var endedNow = time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)

// startsAtInTokyo makes the concert, at a Venue in Asia/Tokyo, start at the
// instant start: its local date and start time are the ones of start there.
func startsAtInTokyo(c *entity.Concert, start time.Time) {
	c.LocalDate = entity.LocalDateIn(start, tsJST)
	c.StartTime = tod(start.In(tsJST))
}

// newEndedFixture builds the use case for a concert starting at start.
func newEndedFixture(t *testing.T, start time.Time) *endedFixture {
	t.Helper()
	f := &endedFixture{
		entries:   entitymocks.NewMockResaleEntryRepository(t),
		users:     entitymocks.NewMockUserRepository(t),
		stocks:    entitymocks.NewMockTicketStockRepository(t),
		mailer:    entitymocks.NewMockResaleEntryEndedEmailSender(t),
		workflows: ucmocks.NewMockWorkflows(t),
		email:     newEmailDeps(t),
	}
	concert := &entity.Concert{Series: &entity.Series{Title: "Liverty Live 2026", OrganizerID: new("org-1")}}
	concert.ID = "event-1"
	startsAtInTokyo(concert, start)
	concert.Venue = &entity.Venue{Name: "Zepp Shinjuku", TimeZone: new("Asia/Tokyo")}
	f.uc = usecase.NewNotificationUseCase(entitymocks.NewMockNotificationRepository(t), entitymocks.NewMockPushSubscriptionRepository(t),
		entitymocks.NewMockPushNotificationSender(t), f.workflows, anyPushMetrics(t), newTestLogger(t),
		usecase.OrderConfirmationDeps{
			Now:               func() time.Time { return endedNow },
			Users:             f.users,
			Concerts:          concertReader(t, concert),
			Stocks:            f.stocks,
			ResaleEntries:     f.entries,
			ResaleEntryMailer: f.mailer,
			Email:             f.email.uc,
			TimeZone:          tsJST,
		}, usecase.NewConcertsDeps{}, usecase.SubjectDeps{Now: func() time.Time { return endedNow }})
	return f
}

// ended makes entry-1 of fan-1 for 2 S席 tickets readable in the state with
// the reason.
func (f *endedFixture) ended(state entity.ResaleEntryState, reason entity.ResaleEntryLostReason) {
	f.entries.EXPECT().Get(mock.Anything, entity.ResaleEntryID("entry-1")).
		RunAndReturn(func(context.Context, entity.ResaleEntryID) (*entity.ResaleEntry, error) {
			return &entity.ResaleEntry{
				ID: "entry-1", OrderID: "order-1", State: state, LostReason: reason,
				Order: &entity.Order{ID: "order-1", UserID: "fan-1", TicketStockID: "stock-1", TicketCount: 2, Status: entity.OrderStatusVoid},
			}, nil
		})
	f.users.EXPECT().Get(mock.Anything, "fan-1").Return(&entity.User{ID: "fan-1", Email: "fan@example.com", PreferredLanguage: f.language}, nil).Maybe()
	f.stocks.EXPECT().Get(mock.Anything, entity.TicketStockID("stock-1"), endedNow).Return(&entity.TicketStock{
		ID: "stock-1", EventID: "event-1", SeatType: &entity.SeatType{Name: "S席", Price: 5000},
	}, nil).Maybe()
}

// sends expects the Email of the ended email, a mail service that has no
// message for it, and the send, which records the email in mail.
func (f *endedFixture) sends(mail *entity.ResaleEntryEndedEmail) {
	f.email.creates(entity.EmailKindResaleEntryEnded, "email-1")
	f.email.notFound("email-1")
	f.mailer.EXPECT().SendEndedEmail(mock.Anything, "email-1", entity.ResaleEntryID("entry-1"), "fan@example.com", mock.Anything).
		RunAndReturn(func(_ context.Context, _ string, _ entity.ResaleEntryID, _ string, m entity.ResaleEntryEndedEmail) (string, error) {
			*mail = m
			return "msg-1", nil
		}).Once()
}

// run runs the send-resale-entry-ended workflow of entry-1 in flow.
func (f *endedFixture) run(flow usecase.Flow) error {
	_, err := f.uc.RunSendResaleEntryEnded(context.Background(), flow, usecase.ResaleEntryEndedRequest{EntryID: "entry-1"})
	return err
}

// pushOf returns the one push of the type the workflow started for fan-1,
// named after the type and the entry, whose subject is the entry.
func pushOf(t *testing.T, flow *inlineFlow, typ entity.NotificationType) usecase.DeliverRequest {
	t.Helper()
	want := usecase.DeliverRequest{UserID: "fan-1", Type: typ, Subject: entity.NotificationSubject{ResaleEntryID: "entry-1"}}
	require.Len(t, flow.starts, 1, "one push")
	assert.Equal(t, usecase.WorkflowDeliverNotification, flow.starts[0].workflow)
	assert.Equal(t, "deliver:"+string(typ)+":entry-1", flow.starts[0].id)
	assert.Equal(t, want, flow.starts[0].input)
	return want
}

// pushedFor runs the real RunDeliver of the started request with the concert open
// for resale or not, in the language, and returns the message the browser
// receives.
func (f *endedFixture) pushedFor(t *testing.T, req usecase.DeliverRequest, start time.Time, reason entity.ResaleEntryLostReason, language string) *entity.NotificationPayload {
	t.Helper()
	r := newSubjectFixture(t)
	r.now = func() time.Time { return endedNow }
	r.fanReadable(renderedFan("fan-1", language))
	r.resaleEntryReadable(&entity.ResaleEntry{ID: "entry-1", OrderID: "order-1", LostReason: reason}, "event-1")
	concert := renderedConcert("event-1")
	startsAtInTokyo(concert, start)
	r.concertsReadable(concert)
	return r.push(t, req)
}

func TestNotificationUseCase_SendResaleEntryEnded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	open := endedNow.Add(72 * time.Hour)
	closed := endedNow.Add(-time.Hour)

	t.Run("lapsed entry", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-resale-entry-ended "Lapsed entry"
		// @spec components/usecase/notification/deliver "Resale entry ended"
		f := newEndedFixture(t, open)
		f.ended(entity.ResaleEntryStateLapsed, entity.ResaleEntryLostReasonUnspecified)
		var mail entity.ResaleEntryEndedEmail
		f.sends(&mail)
		flow := &inlineFlow{}

		require.NoError(t, f.run(flow))
		push := pushOf(t, flow, entity.NotificationTypeResaleEntryLapsed)

		assert.Contains(t, mail.TextBody, "カードへの請求はありません")
		assert.Contains(t, mail.TextBody, "再度お申し込みいただけます")
		assert.Contains(t, mail.TextBody, "/resale-entries")
		assert.Contains(t, mail.TextBody, "S席")
		msg := f.pushedFor(t, push, open, entity.ResaleEntryLostReasonUnspecified, "ja")
		assert.Contains(t, msg.Body, "再度お申し込みください。", "the message invites them to apply again")
		assert.Equal(t, "/resale-entries", msg.Data[entity.NotificationDataKeyURL])
	})

	t.Run("lost at the last draw", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-resale-entry-ended "Lost at the last draw"
		f := newEndedFixture(t, closed)
		f.ended(entity.ResaleEntryStateLost, entity.ResaleEntryLostReasonNoTicketLeft)
		var mail entity.ResaleEntryEndedEmail
		f.sends(&mail)
		flow := &inlineFlow{}

		require.NoError(t, f.run(flow))
		push := pushOf(t, flow, entity.NotificationTypeResaleEntryLost)

		assert.Contains(t, mail.TextBody, "割り当てられるリセールチケットがありませんでした")
		assert.Contains(t, mail.TextBody, "カードへの請求はありません")
		assert.Contains(t, f.pushedFor(t, push, closed, entity.ResaleEntryLostReasonNoTicketLeft, "ja").Body, "公式リセールは落選となりました。")
	})

	t.Run("run again after the email was sent", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-resale-entry-ended "Run again after the email was sent"
		// The run is taken up again after it sent the email: the engine
		// replays the recorded steps, so the mailer (which expects one send)
		// is not asked again.
		f := newEndedFixture(t, open)
		f.ended(entity.ResaleEntryStateLapsed, entity.ResaleEntryLostReasonUnspecified)
		var mail entity.ResaleEntryEndedEmail
		f.sends(&mail)
		flow := newReplayFlow()

		require.NoError(t, f.run(flow))
		require.NoError(t, f.run(flow))
	})

	t.Run("won but not charged while resale is open", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-resale-entry-ended "Won but not charged while resale is open"
		f := newEndedFixture(t, open)
		f.ended(entity.ResaleEntryStateLost, entity.ResaleEntryLostReasonCardNotCharged)
		var mail entity.ResaleEntryEndedEmail
		f.sends(&mail)
		flow := &inlineFlow{}

		require.NoError(t, f.run(flow))
		push := pushOf(t, flow, entity.NotificationTypeResaleEntryLost)

		assert.Contains(t, mail.TextBody, "カードで決済できなかったため、当選を取り消しました")
		assert.Contains(t, mail.TextBody, "別のカードで再度お申し込みいただけます")
		assert.Contains(t, mail.TextBody, "/resale-entries")
		msg := f.pushedFor(t, push, open, entity.ResaleEntryLostReasonCardNotCharged, "ja")
		assert.Contains(t, msg.Body, "別のカードで再度お申し込みいただけます。")
		assert.Contains(t, msg.Body, "請求はありません")
		assert.Equal(t, "/resale-entries", msg.Data[entity.NotificationDataKeyURL])
	})

	t.Run("won but not charged after resale closed", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-resale-entry-ended "Won but not charged after resale closed"
		f := newEndedFixture(t, closed)
		f.ended(entity.ResaleEntryStateLost, entity.ResaleEntryLostReasonCardNotCharged)
		var mail entity.ResaleEntryEndedEmail
		f.sends(&mail)
		flow := &inlineFlow{}

		require.NoError(t, f.run(flow))
		pushOf(t, flow, entity.NotificationTypeResaleEntryLost)

		assert.Contains(t, mail.TextBody, "当選を取り消しました")
		assert.Contains(t, mail.TextBody, "受付は終了しました")
		assert.NotContains(t, mail.TextBody, "再度お申し込み")
	})

	t.Run("concert cancelled", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-resale-entry-ended "Concert cancelled"
		f := newEndedFixture(t, open)
		f.ended(entity.ResaleEntryStateLost, entity.ResaleEntryLostReasonConcertCancelled)
		var mail entity.ResaleEntryEndedEmail
		f.sends(&mail)
		flow := &inlineFlow{}

		require.NoError(t, f.run(flow))
		push := pushOf(t, flow, entity.NotificationTypeResaleEntryLost)

		assert.Contains(t, mail.TextBody, "公演が中止")
		assert.Contains(t, mail.TextBody, "カードへの請求はありません")
		assert.Contains(t, f.pushedFor(t, push, open, entity.ResaleEntryLostReasonConcertCancelled, "ja").Body, "公演中止")
	})

	t.Run("payment not completed before the show", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-resale-entry-ended "Payment not completed before the show"
		f := newEndedFixture(t, closed)
		f.ended(entity.ResaleEntryStateLost, entity.ResaleEntryLostReasonPaymentNotCompletedBeforeShow)
		var mail entity.ResaleEntryEndedEmail
		f.sends(&mail)
		flow := &inlineFlow{}

		require.NoError(t, f.run(flow))
		pushOf(t, flow, entity.NotificationTypeResaleEntryLost)

		assert.Contains(t, mail.TextBody, "決済事業者の障害により入場開始までに決済を完了できなかった")
		assert.Contains(t, mail.TextBody, "カードへの請求はありません")
		assert.Contains(t, mail.TextBody, "受付は終了しました")
	})

	t.Run("listing cancelled", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-resale-entry-ended "Listing cancelled"
		f := newEndedFixture(t, open)
		f.ended(entity.ResaleEntryStateLost, entity.ResaleEntryLostReasonListingCancelled)
		var mail entity.ResaleEntryEndedEmail
		f.sends(&mail)
		flow := &inlineFlow{}

		require.NoError(t, f.run(flow))
		push := pushOf(t, flow, entity.NotificationTypeResaleEntryLost)

		assert.Contains(t, mail.TextBody, "チケットを販売できなくなったため、当選を取り消しました")
		assert.Contains(t, mail.TextBody, "全額をカードに返金します")
		assert.NotContains(t, mail.TextBody, "請求はありません", "the card was charged")
		assert.NotContains(t, mail.TextBody, "受付は終了しました", "resale may still be open")
		msg := f.pushedFor(t, push, open, entity.ResaleEntryLostReasonListingCancelled, "ja")
		assert.Contains(t, msg.Body, "当選を取り消しました")
		assert.Contains(t, msg.Body, "カードに返金します")
		assert.NotContains(t, msg.Body, "請求はありません")
	})

	t.Run("listing cancelled in English", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-resale-entry-ended "Listing cancelled"
		f := newEndedFixture(t, open)
		f.language = "en"
		f.ended(entity.ResaleEntryStateLost, entity.ResaleEntryLostReasonListingCancelled)
		var mail entity.ResaleEntryEndedEmail
		f.sends(&mail)
		flow := &inlineFlow{}

		require.NoError(t, f.run(flow))
		push := pushOf(t, flow, entity.NotificationTypeResaleEntryLost)

		assert.Contains(t, mail.TextBody, "could no longer be sold, so the win was cancelled")
		assert.Contains(t, mail.TextBody, "refunded to your card in full")
		assert.NotContains(t, mail.TextBody, "was not charged")
		msg := f.pushedFor(t, push, open, entity.ResaleEntryLostReasonListingCancelled, "en")
		assert.Contains(t, msg.Body, "refunded to your card")
		assert.NotContains(t, msg.Body, "not charged")
	})

	t.Run("an entry still waiting sends nothing", func(t *testing.T) {
		t.Parallel()
		f := newEndedFixture(t, open)
		f.ended(entity.ResaleEntryStateEntered, entity.ResaleEntryLostReasonUnspecified)

		require.NoError(t, f.run(&inlineFlow{}))
	})

	t.Run("SendResaleEntryEnded starts the workflow named after the entry", func(t *testing.T) {
		t.Parallel()
		f := newEndedFixture(t, open)
		f.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSendResaleEntryEnded, "send-resale-entry-ended:entry-1",
			usecase.ResaleEntryEndedRequest{EntryID: "entry-1"}, mock.Anything).Return(nil).Once()

		require.NoError(t, f.uc.SendResaleEntryEnded(ctx, "entry-1"))
	})
	t.Run("read refused", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-resale-entry-ended "Read refused"
		f := newEndedFixture(t, open)
		f.entries.EXPECT().Get(mock.Anything, entity.ResaleEntryID("entry-1")).Return(nil, apperr.New(codes.Internal, "read"))
		flow := &inlineFlow{}

		err := f.run(flow)

		assert.ErrorIs(t, err, apperr.ErrInternal, "it ends with the failure, which is reported for an admin")
		assert.Empty(t, flow.starts, "nothing is sent")
	})

	t.Run("mail unavailable", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-resale-entry-ended "Mail unavailable"
		// The send step fails and starts no push; the runtime tries it again,
		// and the next try sends the email once.
		f := newEndedFixture(t, open)
		f.ended(entity.ResaleEntryStateLapsed, entity.ResaleEntryLostReasonUnspecified)
		f.email.creates(entity.EmailKindResaleEntryEnded, "email-1")
		f.email.finder.EXPECT().Find(mock.Anything, "email-1").Return("", false, nil).Twice()
		f.mailer.EXPECT().SendEndedEmail(mock.Anything, "email-1", entity.ResaleEntryID("entry-1"), "fan@example.com", mock.Anything).
			Return("", apperr.New(codes.Unavailable, "postmark down")).Once()
		f.mailer.EXPECT().SendEndedEmail(mock.Anything, "email-1", entity.ResaleEntryID("entry-1"), "fan@example.com", mock.Anything).
			Return("msg-1", nil).Once()
		flow := &retryingFlow{}

		require.NoError(t, f.run(flow))

		assert.Equal(t, 2, flow.tries, "the send step was tried again")
		pushOf(t, &flow.inlineFlow, entity.NotificationTypeResaleEntryLapsed)
	})

	t.Run("mail service refuses", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-resale-entry-ended "Mail service refuses"
		f := newEndedFixture(t, open)
		f.ended(entity.ResaleEntryStateLapsed, entity.ResaleEntryLostReasonUnspecified)
		f.email.creates(entity.EmailKindResaleEntryEnded, "email-1")
		f.email.notFound("email-1")
		f.mailer.EXPECT().SendEndedEmail(mock.Anything, "email-1", entity.ResaleEntryID("entry-1"), "fan@example.com", mock.Anything).
			Return("", apperr.New(codes.InvalidArgument, "refused"))
		flow := &inlineFlow{}

		err := f.run(flow)

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument, "it ends with the failure, which is reported for an admin")
		assert.Empty(t, flow.starts, "no push after a refused email")
	})
}

func TestOrderUseCase_StartResaleEntryWorkflow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	entry := func(state entity.ResaleEntryState, reason entity.ResaleEntryLostReason) *entity.ResaleEntry {
		return &entity.ResaleEntry{ID: "entry-1", OrderID: "order-1", State: state, LostReason: reason}
	}

	t.Run("won entry is issued once however often it is delivered", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/order/issue "Refund for a cancelled listing unavailable"
		// The issue stops 24 hours after it started, when an admin is told.
		workflows := ucmocks.NewMockWorkflows(t)
		now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
		uc := usecase.NewOrderUseCase(usecase.OrderDeps{Workflows: workflows, Clock: fixedClock(now), Logger: newTestLogger(t)})
		workflows.EXPECT().Start(mock.Anything, usecase.WorkflowIssue, "issue:order-1", usecase.IssueRequest{ResaleEntryID: "entry-1"}, mock.Anything, mock.Anything).
			RunAndReturn(func(_ context.Context, _, _ string, _ any, opts ...usecase.StartOption) error {
				assert.Equal(t, now.Add(24*time.Hour), usecase.NewStartOptions(opts...).Deadline)
				return nil
			}).Twice()

		require.NoError(t, uc.StartResaleEntryWorkflow(ctx, entry(entity.ResaleEntryStateWon, 0)))
		require.NoError(t, uc.StartResaleEntryWorkflow(ctx, entry(entity.ResaleEntryStateWon, 0)), "the same name starts nothing new")
	})

	for _, tt := range []struct {
		name   string
		state  entity.ResaleEntryState
		reason entity.ResaleEntryLostReason
	}{
		{"lapsed", entity.ResaleEntryStateLapsed, 0},
		{"withdrawn", entity.ResaleEntryStateWithdrawn, 0},
		{"lost at the last draw", entity.ResaleEntryStateLost, entity.ResaleEntryLostReasonNoTicketLeft},
		{"win reverted", entity.ResaleEntryStateLost, entity.ResaleEntryLostReasonCardNotCharged},
	} {
		t.Run(tt.name+" is released", func(t *testing.T) {
			t.Parallel()
			workflows := ucmocks.NewMockWorkflows(t)
			uc := usecase.NewOrderUseCase(usecase.OrderDeps{Workflows: workflows, Clock: time.Now, Logger: newTestLogger(t)})
			workflows.EXPECT().Start(mock.Anything, usecase.WorkflowReleaseCardAuthorization, "release:order-1", entity.OrderID("order-1"), mock.Anything, mock.Anything).
				Return(nil).Once()

			require.NoError(t, uc.StartResaleEntryWorkflow(ctx, entry(tt.state, tt.reason)))
		})
	}

	t.Run("payment not completed before the show is not released again", func(t *testing.T) {
		t.Parallel()
		workflows := ucmocks.NewMockWorkflows(t)
		uc := usecase.NewOrderUseCase(usecase.OrderDeps{Workflows: workflows, Clock: time.Now, Logger: newTestLogger(t)})

		require.NoError(t, uc.StartResaleEntryWorkflow(ctx, entry(entity.ResaleEntryStateLost, entity.ResaleEntryLostReasonPaymentNotCompletedBeforeShow)))
	})

	t.Run("win reverted for a cancelled concert is released", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/order/release-card-authorization "Win reverted for a cancelled concert"
		workflows := ucmocks.NewMockWorkflows(t)
		uc := usecase.NewOrderUseCase(usecase.OrderDeps{Workflows: workflows, Clock: time.Now, Logger: newTestLogger(t)})
		workflows.EXPECT().Start(mock.Anything, usecase.WorkflowReleaseCardAuthorization, "release:order-1", entity.OrderID("order-1"), mock.Anything, mock.Anything).
			Return(nil).Once()

		require.NoError(t, uc.StartResaleEntryWorkflow(ctx, entry(entity.ResaleEntryStateLost, entity.ResaleEntryLostReasonConcertCancelled)))
	})

	t.Run("win reverted after a refund is not released", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/order/release-card-authorization "Win reverted after a refund"
		workflows := ucmocks.NewMockWorkflows(t)
		uc := usecase.NewOrderUseCase(usecase.OrderDeps{Workflows: workflows, Clock: time.Now, Logger: newTestLogger(t)})

		require.NoError(t, uc.StartResaleEntryWorkflow(ctx, entry(entity.ResaleEntryStateLost, entity.ResaleEntryLostReasonListingCancelled)))
		workflows.AssertNotCalled(t, "Start", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	})
}

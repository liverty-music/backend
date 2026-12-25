package usecase_test

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

// deliveryOutcomeCall captures one RecordDeliveryOutcome invocation.
type deliveryOutcomeCall struct{ outcome, reason string }

// captureOutcomes makes m accept every recording and returns the delivery
// outcomes recorded so far, so a test can assert the operational signal was
// emitted with the right labels.
func captureOutcomes(m *ucmocks.MockPushMetrics) func() []deliveryOutcomeCall {
	var (
		mu       sync.Mutex
		outcomes []deliveryOutcomeCall
	)
	m.EXPECT().RecordPushSend(mock.Anything, mock.Anything).Maybe()
	m.EXPECT().RecordDeliveryOutcome(mock.Anything, mock.Anything, mock.Anything).
		Run(func(_ context.Context, outcome, reason string) {
			mu.Lock()
			defer mu.Unlock()
			outcomes = append(outcomes, deliveryOutcomeCall{outcome: outcome, reason: reason})
		}).Maybe()
	return func() []deliveryOutcomeCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]deliveryOutcomeCall(nil), outcomes...)
	}
}

// newCaptureLogger returns a JSON logger writing into the returned buffer so a
// test can assert on emitted log lines.
func newCaptureLogger(t *testing.T) (*logging.Logger, *bytes.Buffer) {
	t.Helper()
	buf := &bytes.Buffer{}
	logger, err := logging.New(
		logging.WithFormat(logging.FormatJSON),
		logging.WithLevel(slog.LevelInfo),
		logging.WithWriter(buf),
	)
	require.NoError(t, err)
	return logger, buf
}

func sub(userID, endpoint string) *entity.PushSubscription {
	return &entity.PushSubscription{UserID: userID, Endpoint: endpoint, P256dh: "p", Auth: "a"}
}

// newConcertsFixture is a subjectFixture in which user-1 (Japanese) can be sent
// a new_concerts notification of artist-1 and event-1.
func newConcertsFixture(t *testing.T) (*subjectFixture, usecase.DeliverRequest) {
	t.Helper()
	f := newSubjectFixture(t)
	f.fanReadable(renderedFan("user-1", "ja"))
	f.artists.EXPECT().Get(mock.Anything, "artist-1").Return(&entity.Artist{ID: "artist-1", Name: "Vaundy"}, nil).Maybe()
	f.concertsReadable(renderedConcert("event-1"))
	return f, usecase.DeliverRequest{
		UserID:  "user-1",
		Type:    entity.NotificationTypeNewConcerts,
		Subject: entity.NotificationSubject{ArtistID: "artist-1", EventIDs: []string{"event-1"}},
	}
}

// capturePushes accepts each send and appends the pushed message to the result.
func (f *subjectFixture) capturePushes(times int) *[]*capturedPush {
	pushed := &[]*capturedPush{}
	f.sender.EXPECT().Send(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, msg []byte, _ string, s *entity.PushSubscription) error {
			*pushed = append(*pushed, &capturedPush{raw: msg, endpoint: s.Endpoint})
			return nil
		}).Times(times)
	return pushed
}

// capturedPush is one send to one browser.
type capturedPush struct {
	raw      []byte
	endpoint string
}

// sendFails makes the send to the endpoint fail with err.
func (f *subjectFixture) sendFails(endpoint string, err error) {
	f.sender.EXPECT().
		Send(mock.Anything, mock.Anything, mock.Anything, mock.MatchedBy(func(s *entity.PushSubscription) bool { return s.Endpoint == endpoint })).
		Return(err).Once()
}

// sendAccepted makes the send to the endpoint succeed.
func (f *subjectFixture) sendAccepted(endpoint string) {
	f.sender.EXPECT().
		Send(mock.Anything, mock.Anything, mock.Anything, mock.MatchedBy(func(s *entity.PushSubscription) bool { return s.Endpoint == endpoint })).
		Return(nil).Once()
}

// @spec components/usecase/notification/deliver "Message identifies its notification"
// @spec components/usecase/notification/deliver "Delivered"
func TestRunDeliver_Delivered(t *testing.T) {
	t.Parallel()

	f, req := newConcertsFixture(t)
	stored := f.recordsAs("01890000-0000-7000-8000-000000000abc")
	f.browsers("user-1", "https://push/1", "https://push/2")
	pushed := f.capturePushes(2)

	id, err := f.deliver(context.Background(), req)

	require.NoError(t, err)
	assert.Equal(t, "01890000-0000-7000-8000-000000000abc", id)
	assert.Equal(t, []deliveryOutcomeCall{{outcome: "delivered", reason: "none"}}, f.outcomes())
	assert.Equal(t, "user-1", stored.UserID)
	assert.Equal(t, entity.NotificationTypeNewConcerts, stored.Type)
	assert.Equal(t, req.Subject, stored.Subject)
	// The same message, carrying the id, reaches every browser.
	require.Len(t, *pushed, 2)
	assert.ElementsMatch(t, []string{"https://push/1", "https://push/2"}, []string{(*pushed)[0].endpoint, (*pushed)[1].endpoint})
	assert.Equal(t, (*pushed)[0].raw, (*pushed)[1].raw)
	for _, p := range *pushed {
		msg := decodeMessage(t, p.raw)
		assert.Equal(t, "01890000-0000-7000-8000-000000000abc", msg.Data[entity.NotificationDataKeyNotificationID])
		assert.Equal(t, "Vaundy", msg.Title)
	}
	// Logged for usage analytics with the fan, the type and the id.
	logs := f.logs.String()
	assert.Contains(t, logs, "notification delivered")
	assert.Contains(t, logs, `"topic":"notification_delivery"`)
	assert.Contains(t, logs, `"user_id":"user-1"`)
	assert.Contains(t, logs, `"notification_type":"new_concerts"`)
	assert.Contains(t, logs, `"notification_id":"01890000-0000-7000-8000-000000000abc"`)
}

// @spec components/usecase/notification/deliver "Message names its type"
func TestRunDeliver_MessageNamesType(t *testing.T) {
	t.Parallel()

	f := newSubjectFixture(t)
	f.fanReadable(renderedFan("user-1", "ja"))
	f.ticketSales.EXPECT().Get(mock.Anything, entity.TicketSaleID("sale-1")).Return(&entity.TicketSale{
		ID: "sale-1", Method: entity.TicketSaleMethodLottery,
		SaleStartTime: time.Date(2026, 10, 5, 18, 0, 0, 0, tsJST),
		SaleEndTime:   time.Date(2026, 10, 22, 23, 59, 0, 0, tsJST),
	}, nil).Once()
	f.concertsReadable(renderedConcert("event-1"))
	f.recordsAs("notif-type-1")
	f.browsers("user-1", "https://push/1", "https://push/2")
	pushed := f.capturePushes(2)

	_, err := f.deliver(context.Background(), usecase.DeliverRequest{
		UserID: "user-1",
		Type:   entity.NotificationTypeSalesReminder,
		Subject: entity.NotificationSubject{
			TicketSaleID: "sale-1", Stage: entity.ReminderStageApplyClose24H, EventID: "event-1",
		},
	})

	require.NoError(t, err)
	require.Len(t, *pushed, 2)
	for _, p := range *pushed {
		assert.Equal(t, map[string]string{
			"url":             "/concerts/event-1",
			"notification_id": "notif-type-1",
			"type":            "sales_reminder",
			"ticket_sale_id":  "sale-1",
			"milestone":       "apply_close_24h",
		}, decodeMessage(t, p.raw).Data)
	}
}

// A type other than sales_reminder carries no sale or stage.
func TestRunDeliver_OnlyAReminderNamesASaleAndStage(t *testing.T) {
	t.Parallel()

	f, req := newConcertsFixture(t)
	msg := f.push(t, req)

	assert.Equal(t, "new_concerts", msg.Data[entity.NotificationDataKeyType])
	assert.NotContains(t, msg.Data, entity.NotificationDataKeyTicketSaleID)
	assert.NotContains(t, msg.Data, entity.NotificationDataKeyMilestone)
}

// @spec components/usecase/notification/deliver "Subject missing a record"
func TestRunDeliver_SubjectMissingARecord(t *testing.T) {
	t.Parallel()

	f := newSubjectFixture(t)

	_, err := f.deliver(context.Background(), usecase.DeliverRequest{
		UserID: "user-1", Type: entity.NotificationTypeLotteryLoss, Subject: entity.NotificationSubject{},
	})

	require.ErrorIs(t, err, apperr.ErrInvalidArgument)
	f.notifs.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
	f.sender.AssertNotCalled(t, "Send", mock.Anything, mock.Anything, mock.Anything)
}

// A concert the subject names that no longer exists makes the subject gone too.
func TestRunDeliver_ConcertDeletedBeforeDelivery(t *testing.T) {
	t.Parallel()

	f := newSubjectFixture(t)
	f.fanReadable(renderedFan("user-1", "ja"))
	f.artists.EXPECT().Get(mock.Anything, "artist-1").Return(&entity.Artist{ID: "artist-1", Name: "Vaundy"}, nil).Once()
	f.concertsReadable(renderedConcert("event-1"))

	_, err := f.deliver(context.Background(), usecase.DeliverRequest{
		UserID: "user-1", Type: entity.NotificationTypeNewConcerts,
		Subject: entity.NotificationSubject{ArtistID: "artist-1", EventIDs: []string{"event-1", "event-deleted"}},
	})

	require.NoError(t, err)
	assert.Equal(t, []deliveryOutcomeCall{{outcome: "failed", reason: "subject_gone"}}, f.outcomes())
	f.notifs.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
}

// A read that fails for another reason fails the delivery, so the request is
// processed again; nothing is recorded or sent.
func TestRunDeliver_ReadFails(t *testing.T) {
	t.Parallel()

	req := usecase.DeliverRequest{
		UserID: "user-1", Type: entity.NotificationTypeConcertCancelled, Subject: entity.NotificationSubject{OrderID: "order-1"},
	}

	t.Run("subject record", func(t *testing.T) {
		t.Parallel()
		f := newSubjectFixture(t)
		f.fanReadable(renderedFan("user-1", "ja"))
		f.orders.EXPECT().Get(mock.Anything, entity.OrderID("order-1")).Return(nil, apperr.New(codes.Unavailable, "db down")).Once()

		_, err := f.deliver(context.Background(), req)

		require.ErrorIs(t, err, apperr.ErrUnavailable)
		f.notifs.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
	})

	t.Run("the fan", func(t *testing.T) {
		t.Parallel()
		f := newSubjectFixture(t)
		f.users.EXPECT().Get(mock.Anything, "user-1").Return(nil, apperr.New(codes.Unavailable, "db down")).Once()

		_, err := f.deliver(context.Background(), req)

		require.ErrorIs(t, err, apperr.ErrUnavailable)
		f.notifs.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
	})

	t.Run("the fan's follows", func(t *testing.T) {
		t.Parallel()
		f := newSubjectFixture(t)
		f.users.EXPECT().Get(mock.Anything, "user-1").Return(renderedFan("user-1", "ja"), nil).Once()
		f.follows.EXPECT().ListByUser(mock.Anything, "user-1").Return(nil, apperr.New(codes.Unavailable, "db down")).Once()

		_, err := f.deliver(context.Background(), req)

		require.ErrorIs(t, err, apperr.ErrUnavailable)
		f.notifs.AssertNotCalled(t, "Create", mock.Anything, mock.Anything)
	})
}

// Observability: a failed delivery emits the WARNING log (with the bounded
// failure_reason label) and the delivery-outcome metric, so the failure is
// detectable without storing the outcome.
func TestRunDeliver_FailedDeliveryEmitsWarningLogAndMetric(t *testing.T) {
	t.Parallel()

	f, req := newConcertsFixture(t)
	f.recordsAs("id-obs")
	f.browsers("user-1")

	_, err := f.deliver(context.Background(), req)
	require.NoError(t, err)

	require.Contains(t, f.outcomes(), deliveryOutcomeCall{outcome: "failed", reason: "no_subscription"})
	logs := f.logs.String()
	assert.Contains(t, logs, `"level":"WARN"`)
	assert.Contains(t, logs, "notification delivery failed")
	assert.Contains(t, logs, `"failure_reason":"no_subscription"`)
	assert.Contains(t, logs, `"notification_id":"id-obs"`)
}

// Observability: the success path emits the delivered metric and no WARNING.
func TestRunDeliver_SuccessEmitsNoWarningLog(t *testing.T) {
	t.Parallel()

	f, req := newConcertsFixture(t)
	f.push(t, req)

	require.Contains(t, f.outcomes(), deliveryOutcomeCall{outcome: "delivered", reason: "none"})
	assert.NotContains(t, f.logs.String(), "notification delivery failed")
	assert.NotContains(t, f.logs.String(), `"level":"WARN"`)
}

// lossNotification is a stored lottery_loss Notification of user-1 for entry-1.
func lossNotification(id string) *entity.Notification {
	return &entity.Notification{
		ID: id, UserID: "user-1", Type: entity.NotificationTypeLotteryLoss,
		Subject:    entity.NotificationSubject{LotteryEntryID: "entry-1"},
		CreateTime: time.Date(2026, 11, 7, 9, 0, 0, 0, time.UTC),
	}
}

// lossFixtureForList makes entry-1 of event-1 readable with no follows.
func lossFixtureForList(t *testing.T) *subjectFixture {
	t.Helper()
	f := newSubjectFixture(t)
	f.lotteryEntryReadable(&entity.LotteryEntry{
		ID: "entry-1", OrderID: "order-1", State: entity.LotteryEntryStateLost, LostReason: entity.LotteryEntryLostReasonNotDrawn,
	}, "event-1")
	f.concertsReadable(renderedConcert("event-1"))
	return f
}

func TestNotificationUseCase_List(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("failed push still listed", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/list "Failed push still listed"
		f := lossFixtureForList(t)
		fan := renderedFan("user-1", "ja")
		f.fanReadable(fan)
		stored := f.recordsAs("notif-1")
		f.browsers("user-1") // No browser registered: the push fails.

		_, err := f.deliver(ctx, usecase.DeliverRequest{
			UserID: "user-1", Type: entity.NotificationTypeLotteryLoss, Subject: entity.NotificationSubject{LotteryEntryID: "entry-1"},
		})
		require.NoError(t, err)
		require.Equal(t, []deliveryOutcomeCall{{outcome: "failed", reason: "no_subscription"}}, f.outcomes())
		f.notifs.EXPECT().ListByUser(mock.Anything, "user-1", 50).Return([]*entity.Notification{stored}, nil).Once()

		listed, err := f.uc.List(ctx, fan)

		require.NoError(t, err)
		require.Len(t, listed, 1)
		assert.Equal(t, "notif-1", listed[0].Notification.ID)
		assert.Equal(t, "Vaundy", listed[0].Message.Title)
		assert.Equal(t, "抽選は落選となりました。【11/20】Zepp Shinjuku\nLiverty Live 2026", listed[0].Message.Body.Text())
	})

	t.Run("language changed since the push", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/list "Language changed since the push"
		f := lossFixtureForList(t)
		f.follows.EXPECT().ListByUser(mock.Anything, "user-1").Return(nil, nil).Once()
		f.notifs.EXPECT().ListByUser(mock.Anything, "user-1", 50).Return([]*entity.Notification{lossNotification("notif-1")}, nil).Once()

		// List is given the fan as they are now; the language at the push is not
		// stored on the Notification.
		listed, err := f.uc.List(ctx, renderedFan("user-1", "en"))

		require.NoError(t, err)
		require.Len(t, listed, 1)
		assert.Equal(t, "Vaundy", listed[0].Message.Title)
		assert.Equal(t, "Your lottery entry was not drawn. Zepp Shinjuku, Nov 20.\nLiverty Live 2026", listed[0].Message.Body.Text())
	})

	t.Run("read and unread", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/list "Read and unread"
		f := lossFixtureForList(t)
		f.follows.EXPECT().ListByUser(mock.Anything, "user-1").Return(nil, nil).Once()
		readAt := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
		read := lossNotification("notif-read")
		read.ReadTime = &readAt
		f.notifs.EXPECT().ListByUser(mock.Anything, "user-1", 50).
			Return([]*entity.Notification{lossNotification("notif-unread"), read}, nil).Once()

		listed, err := f.uc.List(ctx, renderedFan("user-1", "ja"))

		require.NoError(t, err)
		require.Len(t, listed, 2)
		assert.Equal(t, "notif-unread", listed[0].Notification.ID, "newest first, as read")
		assert.Nil(t, listed[0].Notification.ReadTime)
		assert.Equal(t, "notif-read", listed[1].Notification.ID)
		require.NotNil(t, listed[1].Notification.ReadTime)
		assert.True(t, readAt.Equal(*listed[1].Notification.ReadTime))
		assert.False(t, listed[0].Notification.CreateTime.IsZero(), "with its create time")
	})

	t.Run("subject deleted", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/list "Subject deleted"
		f := lossFixtureForList(t)
		f.follows.EXPECT().ListByUser(mock.Anything, "user-1").Return(nil, nil).Once()
		f.orders.EXPECT().Get(mock.Anything, entity.OrderID("order-gone")).Return(nil, apperr.New(codes.NotFound, "order not found")).Once()
		f.notifs.EXPECT().ListByUser(mock.Anything, "user-1", 50).Return([]*entity.Notification{
			{ID: "notif-gone", UserID: "user-1", Type: entity.NotificationTypeConcertCancelled, Subject: entity.NotificationSubject{OrderID: "order-gone"}},
			lossNotification("notif-kept"),
		}, nil).Once()

		listed, err := f.uc.List(ctx, renderedFan("user-1", "ja"))

		require.NoError(t, err)
		require.Len(t, listed, 1)
		assert.Equal(t, "notif-kept", listed[0].Notification.ID)
	})

	t.Run("no notification", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/list "No notification"
		f := newSubjectFixture(t)
		f.notifs.EXPECT().ListByUser(mock.Anything, "user-1", 50).Return(nil, nil).Once()

		listed, err := f.uc.List(ctx, renderedFan("user-1", "ja"))

		require.NoError(t, err)
		assert.NotNil(t, listed)
		assert.Empty(t, listed)
	})

	t.Run("listing fails", func(t *testing.T) {
		t.Parallel()
		f := newSubjectFixture(t)
		f.notifs.EXPECT().ListByUser(mock.Anything, "user-1", 50).Return(nil, apperr.New(codes.Unavailable, "db down")).Once()

		_, err := f.uc.List(ctx, renderedFan("user-1", "ja"))

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("a subject read fails", func(t *testing.T) {
		t.Parallel()
		f := newSubjectFixture(t)
		f.follows.EXPECT().ListByUser(mock.Anything, "user-1").Return(nil, nil).Once()
		f.entries.EXPECT().Get(mock.Anything, entity.LotteryEntryID("entry-1")).Return(nil, apperr.New(codes.Unavailable, "db down")).Once()
		f.notifs.EXPECT().ListByUser(mock.Anything, "user-1", 50).Return([]*entity.Notification{lossNotification("notif-1")}, nil).Once()

		_, err := f.uc.List(ctx, renderedFan("user-1", "ja"))

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}

// Read idempotency: MarkRead loads the record, confirms ownership, and delegates
// the idempotent set to the repository.
func TestMarkRead_OwnedDelegatesToRepo(t *testing.T) {
	t.Parallel()

	f := newSubjectFixture(t)
	f.notifs.EXPECT().Get(anyCtx, "n-1").Return(&entity.Notification{ID: "n-1", UserID: "user-1"}, nil)
	f.notifs.EXPECT().MarkRead(anyCtx, "user-1", "n-1").Return(nil)

	require.NoError(t, f.uc.MarkRead(context.Background(), "user-1", "n-1"))
}

// Cross-user rejection: marking another user's notification is PermissionDenied
// and never reaches the repository mutation.
func TestMarkRead_CrossUserRejected(t *testing.T) {
	t.Parallel()

	f := newSubjectFixture(t)
	f.notifs.EXPECT().Get(anyCtx, "n-1").Return(&entity.Notification{ID: "n-1", UserID: "owner"}, nil)

	err := f.uc.MarkRead(context.Background(), "attacker", "n-1")

	require.ErrorIs(t, err, apperr.ErrPermissionDenied)
	f.notifs.AssertNotCalled(t, "MarkRead", mock.Anything, mock.Anything, mock.Anything)
}

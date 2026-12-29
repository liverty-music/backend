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

// resaleSoldFixture holds the mocks of SendResaleSold under test.
type resaleSoldFixture struct {
	listings *entitymocks.MockResaleListingRepository
	users    *entitymocks.MockUserRepository
	orders   *entitymocks.MockOrderRepository
	mailer   *entitymocks.MockResaleListingSoldEmailSender
	email    *emailDeps
	uc       usecase.NotificationUseCase
	// userGone makes the listing's user read as deleted.
	userGone bool
	// readErr makes reading the listing fail with it.
	readErr error
}

var resaleRefunded = entity.ResaleListingRefundedData{ResaleListingID: "l-1", UserID: "fan-1", OrderID: "order-1", EventID: "event-1"}

func newResaleSoldFixture(t *testing.T, lang string) *resaleSoldFixture {
	t.Helper()
	f := &resaleSoldFixture{
		listings: entitymocks.NewMockResaleListingRepository(t),
		users:    entitymocks.NewMockUserRepository(t),
		orders:   entitymocks.NewMockOrderRepository(t),
		mailer:   entitymocks.NewMockResaleListingSoldEmailSender(t),
		email:    newEmailDeps(t),
	}
	start := time.Date(2026, 11, 20, 19, 0, 0, 0, tsJST)
	concert := &entity.Concert{
		ID: "event-1", LocalDate: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC),
		StartTime: tod(start), Venue: &entity.Venue{Name: "Zepp Shinjuku"},
		Series: &entity.Series{Title: "Liverty Live 2026"},
	}
	f.uc = usecase.NewNotificationUseCase(entitymocks.NewMockNotificationRepository(t), entitymocks.NewMockPushSubscriptionRepository(t),
		entitymocks.NewMockPushNotificationSender(t), ucmocks.NewMockWorkflows(t), anyPushMetrics(t), newTestLogger(t),
		usecase.OrderConfirmationDeps{
			Now:    func() time.Time { return soldEmailNow },
			Orders: f.orders, Users: f.users, Concerts: concertReader(t, concert),
			ResaleListings: f.listings, ResaleMailer: f.mailer, Email: f.email.uc, TimeZone: tsJST,
		}, usecase.NewConcertsDeps{}, usecase.SubjectDeps{Now: time.Now})
	soldAt := time.Date(2026, 11, 13, 18, 20, 0, 0, tsJST)
	f.listings.EXPECT().Get(mock.Anything, entity.ResaleListingID("l-1")).
		RunAndReturn(func(context.Context, entity.ResaleListingID) (*entity.ResaleListing, error) {
			if f.readErr != nil {
				return nil, f.readErr
			}
			return &entity.ResaleListing{
				ID: "l-1", OrderID: "order-1", UserID: "fan-1", EventID: "event-1", Price: 5000,
				Status: entity.ResaleListingStatusSold, SellTime: &soldAt,
			}, nil
		}).Maybe()
	f.users.EXPECT().Get(mock.Anything, "fan-1").
		RunAndReturn(func(context.Context, string) (*entity.User, error) {
			if f.userGone {
				return nil, apperr.New(codes.NotFound, "user not found")
			}
			return &entity.User{ID: "fan-1", Email: "fan@example.com", PreferredLanguage: lang}, nil
		}).Maybe()
	f.orders.EXPECT().Get(mock.Anything, entity.OrderID("order-1")).Return(&entity.Order{
		ID: "order-1", Payment: entity.Payment{CardBrand: "visa", CardLast4: "4242"},
	}, nil).Maybe()
	return f
}

// run runs the send-resale-sold workflow of listing l-1 in flow.
func (f *resaleSoldFixture) run(flow usecase.Flow) error {
	_, err := f.uc.RunSendResaleSold(context.Background(), flow, usecase.ResaleSoldRequest{
		ResaleListingID: "l-1", UserID: "fan-1", OrderID: "order-1", EventID: "event-1",
	})
	return err
}

// sends expects the Email of the sold email, a mail service that has no
// message for it, and the send, which calls then with the message.
func (f *resaleSoldFixture) sends(then func(entity.ResaleListingSoldEmail) (string, error)) {
	f.email.creates(entity.EmailKindResaleSold, "email-1")
	f.email.notFound("email-1")
	f.mailer.EXPECT().SendSoldEmail(mock.Anything, "email-1", entity.ResaleListingID("l-1"), "fan@example.com", mock.Anything).
		RunAndReturn(func(_ context.Context, _ string, _ entity.ResaleListingID, _ string, msg entity.ResaleListingSoldEmail) (string, error) {
			return then(msg)
		}).Once()
}

func TestNotificationUseCase_SendResaleSold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("sold email", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-resale-sold "Sold email"
		// @spec components/usecase/notification/send-resale-sold "Refund card of a sold listing"
		f := newResaleSoldFixture(t, "")
		var sent entity.ResaleListingSoldEmail
		f.sends(func(msg entity.ResaleListingSoldEmail) (string, error) {
			sent = msg
			return "msg-1", nil
		})

		require.NoError(t, f.run(&inlineFlow{}))

		assert.Equal(t, "【Liverty Music】公式リセールでチケットが売れました", sent.Subject)
		assert.Contains(t, sent.TextBody, "Liverty Live 2026")
		assert.Contains(t, sent.TextBody, "2026/11/20")
		assert.Contains(t, sent.TextBody, "Zepp Shinjuku")
		assert.Contains(t, sent.TextBody, "公式リセール")
		assert.Contains(t, sent.TextBody, "価格: 5,000円（税込）")
		assert.Contains(t, sent.TextBody, "リセール手数料: 500円（税込）")
		assert.Contains(t, sent.TextBody, "返金額: 4,500円（税込）")
		assert.Contains(t, sent.TextBody, "VISA 末尾4242")
		assert.Contains(t, sent.TextBody, "カード会社によって異なります")
		assert.Contains(t, sent.TextBody, "入場に使えなくなりました")
	})

	t.Run("sold email in English", func(t *testing.T) {
		t.Parallel()
		f := newResaleSoldFixture(t, "en")
		var sent entity.ResaleListingSoldEmail
		f.sends(func(msg entity.ResaleListingSoldEmail) (string, error) {
			sent = msg
			return "msg-1", nil
		})

		require.NoError(t, f.run(&inlineFlow{}))

		assert.Equal(t, "[Liverty Music] Your ticket was resold", sent.Subject)
	})

	t.Run("listing's user deleted", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-resale-sold "Listing's user deleted"
		f := newResaleSoldFixture(t, "")
		f.userGone = true

		// No Email and no send expectation: either would fail the test.
		require.NoError(t, f.run(&inlineFlow{}))
	})

	t.Run("mail unavailable", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-resale-sold "Mail unavailable"
		f := newResaleSoldFixture(t, "")
		f.sends(func(entity.ResaleListingSoldEmail) (string, error) {
			return "", apperr.New(codes.Unavailable, "postmark down")
		})

		err := f.run(&inlineFlow{})

		assert.ErrorIs(t, err, apperr.ErrUnavailable, "the send step fails, so the runtime tries it again")
	})

	t.Run("read refused", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-resale-sold "Read refused"
		f := newResaleSoldFixture(t, "")
		f.readErr = apperr.New(codes.Internal, "read")

		// No Email and no send expectation: either would fail the test.
		err := f.run(&inlineFlow{})

		assert.ErrorIs(t, err, apperr.ErrInternal, "it ends with the failure, which is reported for an admin")
	})

	t.Run("mail service refuses", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/notification/send-resale-sold "Mail service refuses"
		f := newResaleSoldFixture(t, "")
		f.sends(func(entity.ResaleListingSoldEmail) (string, error) {
			return "", apperr.New(codes.InvalidArgument, "refused")
		})

		err := f.run(&inlineFlow{})

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument, "it ends with the failure, which is reported for an admin")
	})

	t.Run("SendResaleSold starts the workflow named after the listing", func(t *testing.T) {
		t.Parallel()
		workflows := ucmocks.NewMockWorkflows(t)
		uc := usecase.NewNotificationUseCase(entitymocks.NewMockNotificationRepository(t), entitymocks.NewMockPushSubscriptionRepository(t),
			entitymocks.NewMockPushNotificationSender(t), workflows, anyPushMetrics(t), newTestLogger(t),
			usecase.OrderConfirmationDeps{}, usecase.NewConcertsDeps{}, usecase.SubjectDeps{Now: time.Now})
		workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSendResaleSold, "send-resale-sold:l-1",
			usecase.ResaleSoldRequest{ResaleListingID: "l-1", UserID: "fan-1", OrderID: "order-1", EventID: "event-1"}, mock.Anything).Return(nil).Twice()

		// @spec components/usecase/notification/send-resale-sold "Listing announced twice"
		// Both deliveries start the same named workflow, which the runtime
		// runs once.
		require.NoError(t, uc.SendResaleSold(ctx, resaleRefunded))
		require.NoError(t, uc.SendResaleSold(ctx, resaleRefunded))
	})
}

// soldEmailNow is the time the sold email tests' clock reads.
var soldEmailNow = time.Date(2026, 11, 13, 9, 30, 0, 0, time.UTC)

package workflow_test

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
	"github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

// A deliver-notification run starts a send-push run for each browser and
// awaits them in the real engine: a browser whose send fails for good ends its
// own run with an error and leaves the delivery successful.
//
// @spec components/usecase/notification/deliver "One send refused"
func TestDeliverNotification_OneSendRefused(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	client := newClient(t, dsn)

	users := mocks.NewMockUserRepository(t)
	users.EXPECT().Get(mock.Anything, "fan-1").Return(&entity.User{ID: "fan-1", Email: "fan-1@example.com", PreferredLanguage: "ja", TimeZone: "Asia/Tokyo"}, nil).Maybe()
	follows := mocks.NewMockFollowRepository(t)
	follows.EXPECT().ListByUser(mock.Anything, "fan-1").Return(nil, nil).Maybe()
	artists := mocks.NewMockArtistRepository(t)
	artists.EXPECT().Get(mock.Anything, "artist-1").Return(&entity.Artist{ID: "artist-1", Name: "Vaundy"}, nil).Maybe()
	concerts := mocks.NewMockConcertRepository(t)
	concerts.EXPECT().ListByIDs(mock.Anything, mock.Anything).Return([]*entity.Concert{{
		ID: "event-1", LocalDate: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC),
		Venue:   &entity.Venue{Name: "Zepp Shinjuku", TimeZone: new("Asia/Tokyo")},
		Series:  &entity.Series{Title: "Liverty Live 2026", OrganizerID: new("org-1")},
		Artists: []*entity.Artist{{ID: "artist-1", Name: "Vaundy"}},
	}}, nil).Maybe()
	notifications := mocks.NewMockNotificationRepository(t)
	notifications.EXPECT().Create(mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, n *entity.Notification) error {
			n.ID = "notif-1"
			return nil
		}).Once()
	pushSubs := mocks.NewMockPushSubscriptionRepository(t)
	pushSubs.EXPECT().ListByUserIDs(mock.Anything, []string{"fan-1"}).Return([]*entity.PushSubscription{
		{ID: "sub-1", UserID: "fan-1", Endpoint: "https://push/1"},
		{ID: "sub-2", UserID: "fan-1", Endpoint: "https://push/2"},
	}, nil)
	sender := mocks.NewMockPushNotificationSender(t)
	sender.EXPECT().Send(mock.Anything, mock.Anything, mock.Anything, mock.MatchedBy(func(s *entity.PushSubscription) bool { return s.ID == "sub-1" })).Return(nil).Once()
	sender.EXPECT().Send(mock.Anything, mock.Anything, mock.Anything, mock.MatchedBy(func(s *entity.PushSubscription) bool { return s.ID == "sub-2" })).
		Return(apperr.New(codes.Internal, "keys unusable")).Once()
	metrics := ucmocks.NewMockPushMetrics(t)
	metrics.EXPECT().RecordPushSend(mock.Anything, mock.Anything).Maybe()
	metrics.EXPECT().RecordDeliveryOutcome(mock.Anything, "delivered", "none").Once()

	logger, _ := newLogger(t)
	uc := usecase.NewNotificationUseCase(notifications, pushSubs, sender, client, metrics, logger,
		usecase.OrderConfirmationDeps{Now: time.Now},
		usecase.NewConcertsDeps{ArtistRepo: artists, ConcertRepo: concerts, FollowRepo: follows},
		usecase.SubjectDeps{Now: time.Now, Users: users, Follows: follows, Artists: artists, Concerts: concerts})
	startWorker(t, dsn, func(rt *workflow.Runtime) {
		workflow.Register(rt, usecase.WorkflowDeliverNotification, uc.RunDeliver)
		workflow.Register(rt, usecase.WorkflowSendPush, uc.RunSendPush)
	})

	const id = "deliver:new_concerts:fan-1:artist-1"
	require.NoError(t, client.Start(context.Background(), usecase.WorkflowDeliverNotification, id, usecase.DeliverRequest{
		UserID:  "fan-1",
		Type:    entity.NotificationTypeNewConcerts,
		Subject: entity.NotificationSubject{ArtistID: "artist-1", EventIDs: []string{"event-1"}},
	}, usecase.WithTimeout(time.Hour)))

	testutil.Eventually(t, func() bool { return workflowStatus(t, dsn, id) == "SUCCESS" }, waitLimit, 100*time.Millisecond)
	assert.Equal(t, "SUCCESS", workflowStatus(t, dsn, "send-push:notif-1:sub-1"))
	assert.Equal(t, "ERROR", workflowStatus(t, dsn, "send-push:notif-1:sub-2"), "the refused send is reported for an admin")
}

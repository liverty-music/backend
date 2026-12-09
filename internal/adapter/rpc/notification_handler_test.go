package rpc_test

import (
	"context"
	"testing"
	"time"

	notificationv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/notification/v1/notificationv1connect"
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	notificationv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/notification/v1"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	handler "github.com/liverty-music/backend/internal/adapter/rpc"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/liverty-music/backend/pkg/authctx"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func notificationAuthedCtx(sub string) context.Context {
	return authctx.WithClaims(context.Background(), &authctx.Claims{Sub: sub})
}

func newTestNotificationHandler(t *testing.T) (*handler.NotificationHandler, *ucmocks.MockNotificationUseCase, *ucmocks.MockUserUseCase) {
	t.Helper()
	uc := ucmocks.NewMockNotificationUseCase(t)
	ur := ucmocks.NewMockUserUseCase(t)
	logger, err := logging.New()
	require.NoError(t, err)
	return handler.NewNotificationHandler(uc, ur, logger), uc, ur
}

func TestNotificationHandler_ListAndMarkRead(t *testing.T) {
	t.Parallel()

	const (
		extID   = "ext-user-1"
		userID  = "user-uuid-1"
		notifID = "01890000-0000-7000-8000-000000000abc"
	)
	expectCaller := func(ur *ucmocks.MockUserUseCase) {
		ur.EXPECT().ResolveCaller(mock.Anything, extID).Return(&entity.User{ID: userID, ProviderUserID: extID}, nil).Once()
	}

	t.Run("fan marks their notification read", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/rpc/notification "Fan marks their notification read"
		h, uc, ur := newTestNotificationHandler(t)
		expectCaller(ur)
		uc.EXPECT().MarkRead(mock.Anything, userID, notifID).Return(nil).Once()

		_, err := h.MarkRead(notificationAuthedCtx(extID), &notificationv1.MarkReadRequest{
			NotificationId: &entityv1.NotificationId{Value: notifID},
		})

		require.NoError(t, err)
	})

	t.Run("fan lists their notifications", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/rpc/notification "Fan lists their notifications"
		h, uc, ur := newTestNotificationHandler(t)
		expectCaller(ur)
		created := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
		uc.EXPECT().List(mock.Anything, mock.MatchedBy(func(u *entity.User) bool { return u.ID == userID })).Return([]*usecase.ListedNotification{{
			Notification: &entity.Notification{ID: notifID, UserID: userID, Type: entity.NotificationTypeLotteryLoss, CreateTime: created},
			Message: &entity.NotificationMessage{
				Title: "A",
				Body:  entity.NotificationBody{Headline: "抽選は落選となりました。", Detail: "【11/20】ぴあアリーナMM", TourTitle: "前世 2026"},
				Link:  "/concerts/e-1",
				Tag:   "tag",
			},
		}}, nil).Once()

		resp, err := h.List(notificationAuthedCtx(extID), &notificationv1.ListRequest{})

		require.NoError(t, err)
		require.Len(t, resp.GetNotifications(), 1)
		got := resp.GetNotifications()[0]
		assert.Equal(t, notifID, got.GetId().GetValue())
		assert.Equal(t, entityv1.NotificationType_NOTIFICATION_TYPE_LOTTERY_LOSS, got.GetType())
		assert.Equal(t, "A", got.GetTitle())
		assert.Equal(t, "抽選は落選となりました。", got.GetBody().GetHeadline())
		assert.Equal(t, "【11/20】ぴあアリーナMM", got.GetBody().GetDetail())
		assert.Equal(t, "前世 2026", got.GetBody().GetTourTitle())
		assert.Equal(t, "/concerts/e-1", got.GetLink())
		assert.True(t, created.Equal(got.GetCreateTime().AsTime()))
		assert.Nil(t, got.GetReadTime())
	})

	t.Run("not signed in", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/rpc/notification "Not signed in"
		h, _, _ := newTestNotificationHandler(t)

		_, readErr := h.MarkRead(context.Background(), &notificationv1.MarkReadRequest{
			NotificationId: &entityv1.NotificationId{Value: notifID},
		})
		_, listErr := h.List(context.Background(), &notificationv1.ListRequest{})

		assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(readErr))
		assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(listErr))
	})

	t.Run("missing notification", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/rpc/notification "Missing notification"
		// The mocks fail the test if a Notification changes.
		h, _, _ := newTestNotificationHandler(t)
		srv := newFanBoundaryServer(t, func(s *connect.Server) {
			notificationv1connect.RegisterNotificationServiceHandler(s, h)
		})
		client := notificationv1connect.NewNotificationServiceClient(connect.NewClient(connecthttp.NewTransport(srv.Client(), srv.URL)))

		_, readErr := client.MarkRead(withFanToken(&notificationv1.MarkReadRequest{}))

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(readErr))
	})

	t.Run("return NOT_FOUND when the caller has no account", func(t *testing.T) {
		t.Parallel()
		h, _, ur := newTestNotificationHandler(t)
		ur.EXPECT().ResolveCaller(mock.Anything, extID).Return(nil, apperr.ErrNotFound).Once()

		_, err := h.List(notificationAuthedCtx(extID), &notificationv1.ListRequest{})

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

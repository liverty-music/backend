package event_test

import (
	"context"
	"testing"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

// emailChanged is a USER.email_changed announcement of user-1, whose previous
// email was fan@example.com.
func emailChanged(t *testing.T, verified bool) entity.Announcement {
	t.Helper()
	return makeAnnouncementMsg(t, "announcement-1", "", &entityv1.User{
		Id:            &entityv1.UserId{Value: "user-1"},
		Email:         &entityv1.Email{Value: "fan@example.com"},
		EmailVerified: verified,
	})
}

func TestEmailChangeConsumer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("applies the change", func(t *testing.T) {
		t.Parallel()
		users := ucmocks.NewMockUserUseCase(t)
		users.EXPECT().StartApplyEmailChange(mock.Anything, "announcement-1", "user-1").Return(nil).Once()

		err := event.NewEmailChangeConsumer(users, newTestLogger(t)).HandleApply(ctx, emailChanged(t, false))

		assert.NoError(t, err)
	})

	t.Run("tells a verified previous email", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/user/notify-email-change "Verified previous email"
		users := ucmocks.NewMockUserUseCase(t)
		a := emailChanged(t, true)
		users.EXPECT().StartNotifyEmailChange(mock.Anything, "announcement-1", usecase.EmailChangeNotice{
			UserID: "user-1", OldEmail: "fan@example.com", Change: entity.EmailChangeDone, ChangeTime: a.Time,
		}).Return(nil).Once()

		err := event.NewEmailChangeConsumer(users, newTestLogger(t)).HandleNotify(ctx, a)

		assert.NoError(t, err)
	})

	t.Run("tells nothing to an unverified previous email", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/user/notify-email-change "Unverified previous email"
		err := event.NewEmailChangeConsumer(ucmocks.NewMockUserUseCase(t), newTestLogger(t)).HandleNotify(ctx, emailChanged(t, false))

		assert.NoError(t, err)
	})

	t.Run("refuses a malformed announcement", func(t *testing.T) {
		t.Parallel()
		consumer := event.NewEmailChangeConsumer(ucmocks.NewMockUserUseCase(t), newTestLogger(t))

		require.Error(t, consumer.HandleApply(ctx, malformedMsg()))
		require.Error(t, consumer.HandleNotify(ctx, malformedMsg()))
	})
}

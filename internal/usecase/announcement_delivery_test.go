package usecase_test

import (
	"context"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
)

func TestAnnouncementDelivery_RunDeliver(t *testing.T) {
	t.Parallel()
	delivery := usecase.NewAnnouncementDelivery([]usecase.Receiver{
		{Name: "send-email", Subjects: []string{"ORDER.paid"}, Queue: usecase.DeliveryQueue},
		{Name: "process-image", Subjects: []string{"ORDER.paid", "SERIES_IMAGE.uploaded"}, Queue: usecase.SeriesImageQueue, Timeout: time.Hour},
		{Name: "elsewhere", Subjects: []string{"FOLLOW.created"}, Queue: usecase.DeliveryQueue},
	})

	t.Run("starts each receiver of the event under the announcement's id", func(t *testing.T) {
		t.Parallel()
		a := entity.Announcement{ID: "a-1", Subject: "ORDER.paid", About: "x", Position: 7, Payload: []byte("p")}
		flow := &inlineFlow{}

		_, err := delivery.RunDeliver(context.Background(), flow, a)

		require.NoError(t, err)
		assert.Equal(t, []startCall{
			{workflow: "receive:send-email", id: "receive:send-email:a-1", input: a, options: usecase.StartOptions{Timeout: 7 * 24 * time.Hour, Queue: usecase.DeliveryQueue, Priority: 7}},
			{workflow: "receive:process-image", id: "receive:process-image:a-1", input: a, options: usecase.StartOptions{Timeout: time.Hour, Queue: usecase.SeriesImageQueue, Priority: 7}},
		}, flow.starts)
	})

	// @spec components/infrastructure/backend/process/event-delivery "Event newer than the worker"
	t.Run("an event without a receiver is tried again", func(t *testing.T) {
		t.Parallel()
		flow := &inlineFlow{}

		_, err := delivery.RunDeliver(context.Background(), flow, entity.Announcement{ID: "a-1", Subject: "NEW.event"})

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.Empty(t, flow.starts)
	})
}

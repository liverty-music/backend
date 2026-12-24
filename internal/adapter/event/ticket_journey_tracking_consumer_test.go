package event_test

import (
	"context"
	"fmt"
	"testing"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/entity"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTicketJourneyTrackingConsumer_Receive(t *testing.T) {
	t.Parallel()

	journey := func(status entityv1.TicketJourneyStatus) *entityv1.TicketJourney {
		return &entityv1.TicketJourney{
			UserId:      &entityv1.UserId{Value: "user-1"},
			EventId:     &entityv1.EventId{Value: "event-1"},
			Status:      status,
			StatusSetBy: entityv1.TicketJourneyStatusSetBy_TICKET_JOURNEY_STATUS_SET_BY_FAN,
		}
	}

	t.Run("a Tracking change reaches the usecase", func(t *testing.T) {
		t.Parallel()

		discoveryUC := ucmocks.NewMockTicketSaleDiscoveryUseCase(t)
		handler := event.NewTicketJourneyTrackingConsumer(discoveryUC, newTestLogger(t))

		discoveryUC.EXPECT().RunDiscoverOnTracking(anyCtx, inlineFlow{}, "announcement-1", &entity.TicketJourney{
			UserID:      "user-1",
			EventID:     "event-1",
			Status:      entity.TicketJourneyStatusTracking,
			StatusSetBy: entity.TicketJourneySetByFan,
		}).Return(nil).Once()

		msg := makeAnnouncementMsg(t, "announcement-1", "", journey(entityv1.TicketJourneyStatus_TICKET_JOURNEY_STATUS_TRACKING))
		require.NoError(t, handler.Receive(context.Background(), inlineFlow{}, msg))
	})

	// A failure is returned, so the step is tried again; the journey is already
	// stored and answered.
	t.Run("returns the error of the usecase", func(t *testing.T) {
		t.Parallel()

		discoveryUC := ucmocks.NewMockTicketSaleDiscoveryUseCase(t)
		handler := event.NewTicketJourneyTrackingConsumer(discoveryUC, newTestLogger(t))

		discoveryUC.EXPECT().RunDiscoverOnTracking(anyCtx, inlineFlow{}, "announcement-1", &entity.TicketJourney{
			UserID:      "user-1",
			EventID:     "event-1",
			Status:      entity.TicketJourneyStatusTracking,
			StatusSetBy: entity.TicketJourneySetByFan,
		}).Return(fmt.Errorf("gemini unavailable")).Once()

		msg := makeAnnouncementMsg(t, "announcement-1", "", journey(entityv1.TicketJourneyStatus_TICKET_JOURNEY_STATUS_TRACKING))
		err := handler.Receive(context.Background(), inlineFlow{}, msg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "discover ticket sales on tracking of event event-1")
	})

	t.Run("returns error on invalid payload", func(t *testing.T) {
		t.Parallel()

		handler := event.NewTicketJourneyTrackingConsumer(ucmocks.NewMockTicketSaleDiscoveryUseCase(t), newTestLogger(t))

		err := handler.Receive(context.Background(), inlineFlow{}, malformedMsg())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "parse TICKET_JOURNEY.status_changed event")
	})
}

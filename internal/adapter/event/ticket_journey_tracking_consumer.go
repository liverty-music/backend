package event

import (
	"errors"
	"fmt"
	"log/slog"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/eventmsg"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

// TicketJourneyTrackingConsumer handles TICKET_JOURNEY.status_changed by
// searching for the published ticket sales of the tracked event's artists the
// moment a fan starts tracking it. Which series qualify, and every other rule
// of the search, live in TicketSaleDiscoveryUseCase.DiscoverOnTracking; this
// consumer only decodes the message and calls it.
type TicketJourneyTrackingConsumer struct {
	discoveryUC usecase.TicketSaleDiscoveryUseCase
	logger      *logging.Logger
}

// NewTicketJourneyTrackingConsumer creates a new TicketJourneyTrackingConsumer.
func NewTicketJourneyTrackingConsumer(
	discoveryUC usecase.TicketSaleDiscoveryUseCase,
	logger *logging.Logger,
) *TicketJourneyTrackingConsumer {
	return &TicketJourneyTrackingConsumer{discoveryUC: discoveryUC, logger: logger}
}

// Handle processes a TICKET_JOURNEY.status_changed event. A failure is
// returned so the router retries the message and, once the retries are
// exhausted, poison-queues and logs it; the journey was stored and answered
// before this runs, so a failure here never reaches the fan.
//
// The search calls Gemini, which bills a search whether or not its answer
// arrives in time, so a failure is never returned as Unavailable or
// DeadlineExceeded: the router would deliver the message again every minute,
// and a search that always times out would be paid for every minute. The
// daily run searches the series again.
func (h *TicketJourneyTrackingConsumer) Handle(msg *message.Message) error {
	ctx := msg.Context()

	var journey entityv1.TicketJourney
	if err := eventmsg.ParseProtobufData(msg, &journey); err != nil {
		h.logger.Error(ctx, "failed to parse TICKET_JOURNEY.status_changed event", err)
		return fmt.Errorf("parse TICKET_JOURNEY.status_changed event: %w", err)
	}
	eventID := journey.GetEventId().GetValue()
	if eventID == "" {
		err := fmt.Errorf("the TicketJourney names no event")
		h.logger.Error(ctx, "failed to parse TICKET_JOURNEY.status_changed event", err)
		return fmt.Errorf("parse TICKET_JOURNEY.status_changed event: %w", err)
	}

	h.logger.Info(ctx, "processing TICKET_JOURNEY.status_changed event for ticket sale discovery",
		slog.String("event_id", eventID),
	)

	err := h.discoveryUC.DiscoverOnTracking(ctx, &entity.TicketJourney{
		UserID:      journey.GetUserId().GetValue(),
		EventID:     eventID,
		Status:      pb.TicketJourneyStatusFromProto[journey.GetStatus()],
		StatusSetBy: pb.TicketJourneySetByFromProto[journey.GetStatusSetBy()],
	})
	if err != nil {
		if errors.Is(err, apperr.ErrUnavailable) || errors.Is(err, apperr.ErrDeadlineExceeded) {
			// Text only: the router redelivers an error that wraps one of the two.
			return apperr.New(codes.Internal, fmt.Sprintf("discover ticket sales on tracking of event %s: %v", eventID, err))
		}
		return fmt.Errorf("discover ticket sales on tracking of event %s: %w", eventID, err)
	}
	return nil
}

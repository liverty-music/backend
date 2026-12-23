package event

import (
	"context"
	"fmt"
	"log/slog"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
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
// returned so the router redelivers the message and, once the retries are
// exhausted, poison-queues and logs it; the journey was stored and answered
// before this runs, so a failure here never reaches the fan.
func (h *TicketJourneyTrackingConsumer) Handle(ctx context.Context, a entity.Announcement) error {
	return h.handle(ctx, a, h.discoveryUC.DiscoverOnTracking)
}

// Receive handles a TICKET_JOURNEY.status_changed announcement as the workflow
// f: it starts the discovery for the performers and does not wait for it.
func (h *TicketJourneyTrackingConsumer) Receive(ctx context.Context, f usecase.Flow, a entity.Announcement) error {
	return h.handle(ctx, a, func(ctx context.Context, journey *entity.TicketJourney) error {
		return h.discoveryUC.RunDiscoverOnTracking(ctx, f, a.ID, journey)
	})
}

func (h *TicketJourneyTrackingConsumer) handle(ctx context.Context, a entity.Announcement, discover func(context.Context, *entity.TicketJourney) error) error {
	var journey entityv1.TicketJourney
	if err := parsePayload(a, &journey); err != nil {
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

	err := discover(ctx, &entity.TicketJourney{
		UserID:      journey.GetUserId().GetValue(),
		EventID:     eventID,
		Status:      pb.TicketJourneyStatusFromProto[journey.GetStatus()],
		StatusSetBy: pb.TicketJourneySetByFromProto[journey.GetStatusSetBy()],
	})
	if err != nil {
		return fmt.Errorf("discover ticket sales on tracking of event %s: %w", eventID, err)
	}
	return nil
}

package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
)

// TicketSaleAnnouncementUseCase announces newly discovered ticket sales to the
// fans tracking the events they are for. An Organizer's sale is never
// announced.
type TicketSaleAnnouncementUseCase interface {
	// AnnounceDiscoveredSale requests an announcement of the given discovered
	// sale for each fan tracking an event the sale names, or an event of its
	// series when the sale is series-wide, naming the sale and the tour and
	// linking to the fan's tracked event. The sale is read by its id, so the
	// events it names now decide the audience.
	//
	// A request without a series, a sale that no longer exists and a sale that
	// is for no event are no-ops (nil error). Only infrastructure failures
	// return a non-nil error.
	AnnounceDiscoveredSale(ctx context.Context, data entity.TicketSaleDiscoveredData) error
}

type ticketSaleAnnouncementUseCase struct {
	userRepo    entity.UserRepository
	journeyRepo entity.TicketJourneyRepository
	saleRepo    entity.TicketSaleRepository
	workflows   Workflows
	logger      *logging.Logger
}

// Compile-time interface compliance check.
var _ TicketSaleAnnouncementUseCase = (*ticketSaleAnnouncementUseCase)(nil)

// NewTicketSaleAnnouncementUseCase wires the announcement use case.
func NewTicketSaleAnnouncementUseCase(
	userRepo entity.UserRepository,
	journeyRepo entity.TicketJourneyRepository,
	saleRepo entity.TicketSaleRepository,
	workflows Workflows,
	logger *logging.Logger,
) *ticketSaleAnnouncementUseCase {
	return &ticketSaleAnnouncementUseCase{
		userRepo:    userRepo,
		journeyRepo: journeyRepo,
		saleRepo:    saleRepo,
		workflows:   workflows,
		logger:      logger,
	}
}

// AnnounceDiscoveredSale implements [TicketSaleAnnouncementUseCase].
func (uc *ticketSaleAnnouncementUseCase) AnnounceDiscoveredSale(ctx context.Context, data entity.TicketSaleDiscoveredData) error {
	if data.SeriesID == "" {
		uc.logger.Warn(ctx, "ticket_sale_announcement: empty series_id, skipping",
			slog.String("ticket_sale_id", data.TicketSaleID),
		)
		return nil
	}

	// The audience is every fan with a Tracking journey on an event the sale
	// names, or on an event of the series when it is series-wide, each with
	// the event the announcement links them to; nobody when it is for no event.
	// The sale is read now: the announcement does not say whether it is
	// series-wide, and an event it named may have been deleted since.
	sale, err := uc.saleRepo.Get(ctx, entity.TicketSaleID(data.TicketSaleID))
	if errors.Is(err, apperr.ErrNotFound) {
		uc.logger.Warn(ctx, "ticket_sale_announcement: the sale no longer exists, skipping",
			slog.String("ticket_sale_id", data.TicketSaleID),
		)
		return nil
	}
	if err != nil {
		return fmt.Errorf("ticket_sale_announcement: read the sale: %w", err)
	}
	audience := sale.ReminderAudience()
	if audience.IsEmpty() {
		return nil
	}
	var trackers []*entity.SeriesTracker
	if audience.SeriesID != "" {
		trackers, err = uc.journeyRepo.ListUserIDsTrackingSeries(ctx, audience.SeriesID)
	} else {
		trackers, err = uc.journeyRepo.ListUserIDsTrackingEvents(ctx, audience.EventIDs)
	}
	if err != nil {
		return fmt.Errorf("ticket_sale_announcement: list tracking users: %w", err)
	}
	if len(trackers) == 0 {
		return nil
	}

	// Request one announcement per audience member: start the
	// deliver-notification workflow, which records a durable Notification and
	// dispatches the push. This
	// announcement fires once immediately from the discovery job's daily
	// 21:00 JST run (no quiet-hours constraint); the message follows the
	// recipient's language and time zone, and links to the recipient's tracked
	// event.
	for _, tr := range trackers {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		// TODO(perf): batch user hydration when UserRepository gains ListByIDs.
		if _, err := uc.userRepo.Get(ctx, tr.UserID); err != nil {
			uc.logger.Warn(ctx, "ticket_sale_announcement: failed to hydrate user; skipping",
				slog.String("user_id", tr.UserID),
				slog.String("error", err.Error()),
			)
			continue
		}

		// Named after the recipient and the sale, so a repeated run notifies
		// a recipient once.
		id := deliverWorkflowID(entity.NotificationTypeTicketSaleAnnouncement, tr.UserID, data.TicketSaleID)
		if err := uc.workflows.Start(ctx, WorkflowDeliverNotification, id, DeliverRequest{
			UserID:  tr.UserID,
			Type:    entity.NotificationTypeTicketSaleAnnouncement,
			Subject: entity.NotificationSubject{TicketSaleID: data.TicketSaleID, EventID: tr.EventID},
		}, WithTimeout(deliverTimeout)); err != nil {
			// Surface so the sale is announced again; the recipients already
			// started are not started again.
			return fmt.Errorf("ticket_sale_announcement: start the notification of user %s: %w", tr.UserID, err)
		}
	}
	return nil
}

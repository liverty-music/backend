package event

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-logging/logging"
)

// ResaleListingRefundedConsumer handles RESALE_LISTING.refunded events:
// the sold email to the listing's user. It is idempotent by the listing id,
// so a redelivery sends no second email. While the mail service is
// unavailable the router delivers the message again after a minute, as often
// as it takes: RecordRefund announces the refund once, so this delivery is
// the only way the user is told. Any other error makes the router retry, and
// after the retry limit the message goes to the poison queue.
type ResaleListingRefundedConsumer struct {
	notificationUC usecase.NotificationUseCase
	logger         *logging.Logger
}

// NewResaleListingRefundedConsumer creates a new ResaleListingRefundedConsumer.
func NewResaleListingRefundedConsumer(notificationUC usecase.NotificationUseCase, logger *logging.Logger) *ResaleListingRefundedConsumer {
	return &ResaleListingRefundedConsumer{notificationUC: notificationUC, logger: logger}
}

// Handle sends the listing's sold email.
func (h *ResaleListingRefundedConsumer) Handle(ctx context.Context, a entity.Announcement) error {
	data, err := parseResaleListingRefunded(a)
	if err != nil {
		h.logger.Error(ctx, "failed to parse RESALE_LISTING.refunded event", err)
		return fmt.Errorf("parse RESALE_LISTING.refunded event: %w", err)
	}
	h.logger.Info(ctx, "processing RESALE_LISTING.refunded for the sold email",
		slog.String("resale_listing_id", data.ResaleListingID))
	if err := h.notificationUC.SendResaleSold(ctx, data); err != nil {
		return fmt.Errorf("send resale sold email for listing %s: %w", data.ResaleListingID, err)
	}
	return nil
}

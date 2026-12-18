package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
)

// ResaleListingSoldEmails reads one ResaleListing and records its sold email.
// A minimal interface over the resale listing repository. Interfaces are
// defined where consumed (AGENTS.md rule).
type ResaleListingSoldEmails interface {
	// Get returns the listing with the given id.
	Get(ctx context.Context, id entity.ResaleListingID) (*entity.ResaleListing, error)
	// ListByOrder returns every listing of the Order's Tickets.
	ListByOrder(ctx context.Context, orderID entity.OrderID) ([]*entity.ResaleListing, error)
	// MarkSoldEmailSent sets the listing's sold email send time when it is
	// unset.
	//
	// # Possible errors
	//
	//   - NotFound: no listing has the id.
	MarkSoldEmailSent(ctx context.Context, id entity.ResaleListingID, at time.Time) error
}

// WorkflowSendResaleSold is the registered name of
// NotificationUseCase.RunSendResaleSold.
const WorkflowSendResaleSold = "send-resale-sold"

// ResaleSoldRequest is the input of send-resale-sold: the refunded listing,
// with its user, Order and event.
type ResaleSoldRequest struct {
	// ResaleListingID is the refunded listing.
	ResaleListingID string `json:"resale_listing_id"`
	// UserID is the listing's user.
	UserID string `json:"user_id"`
	// OrderID is the Order whose charge the user was refunded from.
	OrderID string `json:"order_id"`
	// EventID is the event the listed Ticket admitted to.
	EventID string `json:"event_id"`
}

// SendResaleSold implements [NotificationUseCase].
func (uc *notificationUseCase) SendResaleSold(ctx context.Context, refunded entity.ResaleListingRefundedData) error {
	return uc.startEmailWorkflow(ctx, WorkflowSendResaleSold, refunded.ResaleListingID, ResaleSoldRequest{
		ResaleListingID: refunded.ResaleListingID, UserID: refunded.UserID, OrderID: refunded.OrderID, EventID: refunded.EventID,
	})
}

// RunSendResaleSold implements [NotificationUseCase].
func (uc *notificationUseCase) RunSendResaleSold(ctx context.Context, f Flow, in ResaleSoldRequest) (struct{}, error) {
	d := uc.orderConfirmation
	_, err := SendEmail(ctx, f, d.Email, EmailRequest[renderedEmail]{
		Kind: entity.EmailKindResaleSold,
		Prepare: func(ctx context.Context) (renderedEmail, bool, error) {
			return uc.prepareResaleSold(ctx, in)
		},
		Send: func(ctx context.Context, emailID string, c renderedEmail) (string, error) {
			return d.ResaleMailer.SendSoldEmail(ctx, emailID, entity.ResaleListingID(in.ResaleListingID), c.To,
				entity.ResaleListingSoldEmail{Subject: c.Subject, TextBody: c.TextBody})
		},
	})
	return struct{}{}, err
}

// prepareResaleSold reads the listing, its user, Order and concert and
// renders the sold email. A listing whose user no longer exists sends nothing:
// the refund does not depend on the user, and there is no one left to tell.
func (uc *notificationUseCase) prepareResaleSold(ctx context.Context, in ResaleSoldRequest) (renderedEmail, bool, error) {
	d := uc.orderConfirmation
	listing, err := d.ResaleListings.Get(ctx, entity.ResaleListingID(in.ResaleListingID))
	if err != nil {
		return renderedEmail{}, false, err
	}
	if !listing.SoldEmailDue() {
		return renderedEmail{}, false, nil
	}
	user, err := d.Users.Get(ctx, in.UserID)
	if errors.Is(err, apperr.ErrNotFound) {
		uc.logger.Info(ctx, "skipped the sold email: the listing's user no longer exists",
			slog.String("resale_listing_id", string(listing.ID)))
		return renderedEmail{}, false, nil
	}
	if err != nil {
		return renderedEmail{}, false, err
	}
	order, err := d.Orders.Get(ctx, entity.OrderID(in.OrderID))
	if err != nil {
		return renderedEmail{}, false, err
	}
	concerts, err := d.Concerts.ListByIDs(ctx, []string{in.EventID})
	if err != nil {
		return renderedEmail{}, false, err
	}
	if len(concerts) == 0 {
		return renderedEmail{}, false, apperr.New(codes.NotFound, "the listing's concert was not found")
	}
	content := resaleSoldContent{
		orderConfirmationContent: orderConfirmationContent{order: order, concert: concerts[0], tz: d.TimeZone},
		listing:                  listing,
	}
	email := content.email(user.EmailLanguage())
	return renderedEmail{To: user.Email, Subject: email.Subject, TextBody: email.TextBody}, true, nil
}

// resaleSoldContent is everything the sold email shows.
type resaleSoldContent struct {
	orderConfirmationContent
	listing *entity.ResaleListing
}

// email renders the sold email in lang ("ja" or "en").
func (c resaleSoldContent) email(lang string) entity.ResaleListingSoldEmail {
	date := c.concert.LocalDate
	card := strings.ToUpper(c.order.Payment.CardBrand)
	var b strings.Builder
	if lang == "en" {
		fmt.Fprintf(&b, "Your ticket was resold through official resale.\n\n")
		fmt.Fprintf(&b, "[Concert]\n%s\nDate: %s  Doors %s / Start %s\nVenue: %s\n\n",
			c.concertTitle(), date.Format("Jan 2, 2006 (Mon)"),
			c.clock(c.concert.OpenTime, "TBA"), c.clock(c.concert.StartTime, "TBA"), c.venueName())
		fmt.Fprintf(&b, "[Resale]\nTickets resold: 1\nPrice: JPY %s (tax included)\nResale fee: JPY %s (tax included)\nRefund: JPY %s (tax included)\n\n",
			entity.FormatYen(c.listing.Price), entity.FormatYen(c.listing.Fee()), entity.FormatYen(c.listing.RefundAmount()))
		fmt.Fprintf(&b, "[Refund]\nThe refund goes to the card you paid with (%s ending in %s). When it appears on your statement depends on your card issuer.\n\n",
			card, c.order.Payment.CardLast4)
		fmt.Fprintf(&b, "[Please note]\nThe resold ticket is no longer valid for entry.\n")
		return entity.ResaleListingSoldEmail{
			Subject:  "[Liverty Music] Your ticket was resold",
			TextBody: b.String(),
		}
	}

	fmt.Fprintf(&b, "公式リセールに出品したチケットが売れました。\n\n")
	fmt.Fprintf(&b, "■ 公演\n%s\n日時: %d/%d/%d(%s) 開場 %s / 開演 %s\n会場: %s\n\n",
		c.concertTitle(), date.Year(), int(date.Month()), date.Day(), entity.WeekdaysJA[date.Weekday()],
		c.clock(c.concert.OpenTime, "未定"), c.clock(c.concert.StartTime, "未定"), c.venueName())
	fmt.Fprintf(&b, "■ リセール内容\n枚数: 1枚\n価格: %s円（税込）\nリセール手数料: %s円（税込）\n返金額: %s円（税込）\n\n",
		entity.FormatYen(c.listing.Price), entity.FormatYen(c.listing.Fee()), entity.FormatYen(c.listing.RefundAmount()))
	fmt.Fprintf(&b, "■ 返金について\nご購入時のカード（%s 末尾%s）に返金します。明細に反映される時期はカード会社によって異なります。\n\n",
		card, c.order.Payment.CardLast4)
	fmt.Fprintf(&b, "■ ご注意\nリセールされたチケットは入場に使えなくなりました。\n")
	return entity.ResaleListingSoldEmail{
		Subject:  "【Liverty Music】公式リセールでチケットが売れました",
		TextBody: b.String(),
	}
}

package usecase

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"

	"github.com/liverty-music/backend/internal/entity"
)

const (
	// WorkflowConfirmLotteryEntry is the stable name of the workflow that
	// decides whether a card authorization becomes a lottery entry
	// ([LotteryEntryUseCase.RunConfirm]).
	WorkflowConfirmLotteryEntry = "confirm-lottery-entry"

	// WorkflowConfirmResaleEntry is the stable name of the workflow that
	// decides whether a card authorization becomes a resale entry
	// ([ResaleEntryUseCase.RunConfirm]).
	WorkflowConfirmResaleEntry = "confirm-resale-entry"
)

// ConfirmWorkflowID names the decision of a card authorization: one per card
// authorization, so the fan's Confirm and the payment provider's notice share
// it. A card authorization pays for one kind of entry, so the two workflows
// never share an id.
func ConfirmWorkflowID(cardAuthorizationID string) string {
	return "confirm:" + cardAuthorizationID
}

// ConfirmRequest is the input of the confirm workflows. The tags pin the
// recorded names, which a resumed run reads.
type ConfirmRequest struct {
	// CardAuthorizationID is the card authorization to decide.
	CardAuthorizationID string `json:"card_authorization_id"`
}

// ConfirmResult is the outcome of a confirm workflow: the entry was made, or
// it was refused and the card authorization released.
type ConfirmResult struct {
	// Refusal is why no entry was made; nil when one was.
	Refusal *Refusal `json:"refusal,omitempty"`
}

// Refusal is an expected failure that a workflow records as its result, so it
// pages no admin and every caller that waits for the workflow gets it.
type Refusal struct {
	// Code is the code of the failure.
	Code codes.Code `json:"code"`
	// Message is its message.
	Message string `json:"message"`
}

// newRefusal records err, an apperr error, as a Refusal.
func newRefusal(err error) *Refusal {
	if ae, ok := errors.AsType[*apperr.AppErr](err); ok {
		return &Refusal{Code: ae.Code, Message: ae.Msg}
	}
	return &Refusal{Code: codes.Unknown, Message: err.Error()}
}

// err returns the refusal as the error it was made from; nil for none.
func (r *Refusal) err(attrs ...slog.Attr) error {
	if r == nil {
		return nil
	}
	return apperr.New(r.Code, r.Message, attrs...)
}

// entryConfirmation is what the confirm workflows of the two kinds of entry
// share: starting the decision of a card authorization, waiting for it, and
// releasing the card authorization after a refusal.
type entryConfirmation struct {
	// workflow is the name of the kind's workflow.
	workflow           string
	workflows          Workflows
	cardAuthorizations entity.CardAuthorizationRepository
	clock              Clock
	logger             *logging.Logger
}

// start starts the decision of the card authorization. One that already
// started, or ended, is left as it is.
func (c entryConfirmation) start(ctx context.Context, cardAuthorizationID string) error {
	return c.workflows.Start(ctx, c.workflow, ConfirmWorkflowID(cardAuthorizationID),
		ConfirmRequest{CardAuthorizationID: cardAuthorizationID},
		WithQueue(CheckoutQueue), WithDeadline(c.clock().Add(paymentWorkflowDeadline)))
}

// decide starts the decision of the card authorization, or joins the one that
// runs, and waits for it. It fails with the refusal when no entry was made, and
// with Unavailable when the decision has not ended within [callerWait].
func (c entryConfirmation) decide(ctx context.Context, cardAuthorizationID string) error {
	if err := c.start(ctx, cardAuthorizationID); err != nil {
		return err
	}
	result, err := awaitForCaller[ConfirmResult](ctx, c.workflows, ConfirmWorkflowID(cardAuthorizationID), "the entry is still being confirmed")
	if err != nil {
		return err
	}
	return result.Refusal.err(slog.String("card_authorization_id", cardAuthorizationID))
}

// authorizedCard is a card authorization as the step that reads it records it:
// what the decision needs of it, without its secret.
type authorizedCard struct {
	Status        entity.CardAuthorizationStatus  `json:"status"`
	Amount        int64                           `json:"amount"`
	CardBrand     entity.CardBrand                `json:"card_brand"`
	ExpireTime    *time.Time                      `json:"expire_time,omitempty"`
	Purpose       entity.CardAuthorizationPurpose `json:"purpose"`
	UserID        entity.UserID                   `json:"user_id"`
	TicketSaleID  entity.TicketSaleID             `json:"ticket_sale_id,omitempty"`
	TicketStockID entity.TicketStockID            `json:"ticket_stock_id"`
	EventID       string                          `json:"event_id"`
	TicketCount   int                             `json:"ticket_count"`
	ReferralCode  *entity.ReferralCode            `json:"referral_code,omitempty"`
}

func newAuthorizedCard(a *entity.CardAuthorization) authorizedCard {
	p := a.Purchase
	return authorizedCard{
		Status: a.Status, Amount: a.Amount, CardBrand: a.CardBrand, ExpireTime: a.ExpireTime,
		Purpose: p.Purpose, UserID: p.UserID, TicketSaleID: p.TicketSaleID, TicketStockID: p.TicketStockID,
		EventID: p.EventID, TicketCount: p.TicketCount, ReferralCode: p.ReferralCode,
	}
}

// entity returns the card authorization id as it was read.
func (c authorizedCard) entity(id string) *entity.CardAuthorization {
	return &entity.CardAuthorization{
		ID: id, Status: c.Status, Amount: c.Amount, CardBrand: c.CardBrand, ExpireTime: c.ExpireTime,
		Purchase: entity.CardAuthorizationPurchase{
			Purpose: c.Purpose, UserID: c.UserID, TicketSaleID: c.TicketSaleID, TicketStockID: c.TicketStockID,
			EventID: c.EventID, TicketCount: c.TicketCount, ReferralCode: c.ReferralCode,
		},
	}
}

// makeEntry makes the entry of one kind and its Pending Order from an
// authorized card. It returns why the card authorization is refused, or err
// when it cannot tell.
type makeEntry func(ctx context.Context, authorization *entity.CardAuthorization) (refusal *Refusal, err error)

// run is the body of a confirm workflow, in three steps: "read" reads the card
// authorization at the payment provider; "decide" makes the entry with entry
// and records the outcome in the same transaction, so an entry never stands
// beside a recorded refusal; "release" gives the card authorization back, only
// after a recorded refusal.
func (c entryConfirmation) run(ctx context.Context, f Flow, in ConfirmRequest, entry makeEntry) (ConfirmResult, error) {
	card, err := Step(ctx, f, "read", func(ctx context.Context) (authorizedCard, error) {
		authorization, err := c.cardAuthorizations.Get(ctx, in.CardAuthorizationID)
		if err != nil {
			return authorizedCard{}, err
		}
		return newAuthorizedCard(authorization), nil
	})
	if err != nil {
		return ConfirmResult{}, err
	}
	result, err := Transaction(ctx, f, "decide", func(ctx context.Context) (ConfirmResult, error) {
		refusal, err := entry(ctx, card.entity(in.CardAuthorizationID))
		return ConfirmResult{Refusal: refusal}, err
	})
	if err != nil || result.Refusal == nil {
		return result, err
	}
	if _, err := Step(ctx, f, "release", func(ctx context.Context) (struct{}, error) {
		return struct{}{}, c.cardAuthorizations.Release(ctx, in.CardAuthorizationID)
	}); err != nil {
		return ConfirmResult{}, err
	}
	c.logger.Info(ctx, "confirm: rejected card authorization released",
		slog.String("workflow", c.workflow),
		slog.String("card_authorization_id", in.CardAuthorizationID),
		slog.String("refusal", result.Refusal.Message),
	)
	return result, nil
}

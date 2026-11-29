package payment

import (
	"context"
	"time"

	stripe "github.com/stripe/stripe-go/v87"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// The refund metadata that names the purpose of each refund of a charge, so the
// provider's record tells them apart: an idempotency key is a request header and
// is not on the Refund object.
const (
	refundMetadataPurpose         = "purpose"
	refundMetadataResaleListingID = "resale_listing_id"
	refundMetadataDisputeID       = "dispute_id"

	refundPurposeOrder         = "order_refund"
	refundPurposeResaleListing = "resale_listing_refund"
	refundPurposeDispute       = "dispute_refund"
)

// IsPaymentAuthenticated reports whether the cardholder verified the captured
// payment: the card issuer authenticated them (3D Secure), or the payment used
// a wallet that authenticates with a network-token cryptogram. Only Apple Pay
// counts among wallets: a Google Pay payment of a card saved in the Google
// account carries no device authentication, and the charge field that tells the
// two apart is not confirmed (design Decision 6). An authentication attempt the
// issuer only acknowledged does not count.
//
// # Possible errors
//
//   - FailedPrecondition: the payment is not captured.
//   - NotFound: no payment has the id.
//   - Unavailable: the payment provider cannot be reached.
func (p *StripeOrderPayments) IsPaymentAuthenticated(ctx context.Context, providerPaymentID string) (bool, error) {
	charge, err := p.capturedCharge(ctx, providerPaymentID)
	if err != nil {
		return false, err
	}
	details := charge.PaymentMethodDetails
	if details == nil || details.Card == nil {
		return false, nil
	}
	card := details.Card
	if card.ThreeDSecure != nil && card.ThreeDSecure.Result == stripe.ChargePaymentMethodDetailsCardThreeDSecureResultAuthenticated {
		return true, nil
	}
	return card.Wallet != nil && card.Wallet.Type == stripe.PaymentMethodCardWalletTypeApplePay, nil
}

// FindRefund returns the refund of the payment's charge that carries the
// purpose, and nil when there is none. The refunds made outside the platform
// are returned as one: their total, with the latest one's id and time. A failed
// or canceled refund returned no money and does not count.
//
// # Possible errors
//
//   - FailedPrecondition: the payment is not captured.
//   - NotFound: no payment has the id.
//   - Unavailable: the payment provider cannot be reached.
func (p *StripeOrderPayments) FindRefund(ctx context.Context, providerPaymentID string, purpose entity.RefundPurpose) (*entity.ProviderRefund, error) {
	chargeID, err := p.GetProviderChargeID(ctx, providerPaymentID)
	if err != nil {
		return nil, err
	}
	params := &stripe.RefundListParams{Charge: stripe.String(chargeID)}
	params.Limit = new(int64(100))
	var found *entity.ProviderRefund
	for refund, err := range p.client.V1Refunds.List(ctx, params).All(ctx) {
		if err != nil {
			return nil, toRetriedReadAppErr(ctx, err, "failed to list the charge's refunds", p.logger)
		}
		if refund.Status == stripe.RefundStatusFailed || refund.Status == stripe.RefundStatusCanceled {
			continue
		}
		if !refundHasPurpose(refund.Metadata, purpose) {
			continue
		}
		// The list is newest first.
		if found == nil {
			found = &entity.ProviderRefund{ProviderRefundID: refund.ID, RefundTime: time.Unix(refund.Created, 0).UTC()}
		}
		found.Amount += refund.Amount
		if !purpose.OutsidePlatform {
			break
		}
	}
	return found, nil
}

func refundHasPurpose(metadata map[string]string, purpose entity.RefundPurpose) bool {
	if purpose.OutsidePlatform {
		// Every refund the platform makes carries its purpose.
		return metadata[refundMetadataPurpose] == ""
	}
	if purpose.DisputeID != "" {
		return metadata[refundMetadataPurpose] == refundPurposeDispute &&
			metadata[refundMetadataDisputeID] == string(purpose.DisputeID)
	}
	return metadata[refundMetadataPurpose] == refundPurposeOrder
}

// capturedCharge returns the captured charge of the payment.
func (p *StripeOrderPayments) capturedCharge(ctx context.Context, providerPaymentID string) (*stripe.Charge, error) {
	params := &stripe.PaymentIntentRetrieveParams{}
	params.AddExpand("latest_charge")
	pi, err := p.client.V1PaymentIntents.Retrieve(ctx, providerPaymentID, params)
	if err != nil {
		return nil, toRetriedReadAppErr(ctx, err, "failed to retrieve the PaymentIntent", p.logger)
	}
	if pi.Status != stripe.PaymentIntentStatusSucceeded || pi.LatestCharge == nil || pi.LatestCharge.ID == "" {
		return nil, apperr.New(codes.FailedPrecondition, "the payment has no captured charge")
	}
	return pi.LatestCharge, nil
}

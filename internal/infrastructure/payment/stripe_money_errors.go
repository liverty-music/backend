package payment

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	stripe "github.com/stripe/stripe-go/v87"
)

// toMoneyAppErr maps a failure of a request that moves money or answers a
// dispute by what it tells about the effect: 429 and 503 were not processed,
// and 409 says a request with the same idempotency key is still in flight, whose
// answer a repeat gets (all Unavailable, retried), any other 5xx leaves the outcome unknown (Internal:
// "treat the outcome of a request that returns 500 as indeterminate", and
// Stripe stores that answer under the idempotency key), and every other
// failure maps as [toPaymentAppErr] does.
func toMoneyAppErr(ctx context.Context, err error, msg string, logger *logging.Logger) error {
	stripeErr, ok := errors.AsType[*stripe.Error](err)
	if !ok {
		return toPaymentAppErr(ctx, err, msg, logger)
	}
	var code codes.Code
	switch status := stripeErr.HTTPStatusCode; {
	case status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable || status == http.StatusConflict:
		code = codes.Unavailable
	case status >= http.StatusInternalServerError:
		code = codes.Internal
	default:
		return toPaymentAppErr(ctx, err, msg, logger)
	}
	logger.Warn(ctx, msg,
		slog.String("stripe_error_type", string(stripeErr.Type)),
		slog.String("stripe_error_code", string(stripeErr.Code)),
		slog.Int("stripe_http_status", stripeErr.HTTPStatusCode),
		slog.String("stripe_message", stripeErr.Msg),
	)
	return apperr.Wrap(err, code, msg)
}

// toRetriedReadAppErr maps a failed read as [toPaymentAppErr] does, except
// that a rate limit or a 503 is Unavailable, which a workflow retries: nothing
// was processed.
func toRetriedReadAppErr(ctx context.Context, err error, msg string, logger *logging.Logger) error {
	if stripeErr, ok := errors.AsType[*stripe.Error](err); ok &&
		(stripeErr.HTTPStatusCode == http.StatusTooManyRequests || stripeErr.HTTPStatusCode == http.StatusServiceUnavailable) {
		return toMoneyAppErr(ctx, err, msg, logger)
	}
	return toPaymentAppErr(ctx, err, msg, logger)
}

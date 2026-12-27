package payment

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/pannpers/go-logging/logging"
	"github.com/stripe/stripe-go/v87"
)

// stripeLog writes the Stripe SDK's log through the application logger. The
// SDK's default logger writes plain "[ERROR]" lines to stderr, which are
// recorded at ERROR, for every failed request, also one that a workflow step
// makes again. The SDK cannot know what its caller does with a failure, and
// every call of this package logs or returns it, so the SDK's errors and
// warnings are WARNING here. Its info and debug entries are dropped, as its
// default logger drops them: they hold request details.
type stripeLog struct{ logger *logging.Logger }

var _ stripe.ContextLeveledLoggerInterface = stripeLog{}

// Errorf implements [stripe.ContextLeveledLoggerInterface].
func (l stripeLog) Errorf(ctx context.Context, format string, v ...any) { l.warn(ctx, format, v) }

// Warnf implements [stripe.ContextLeveledLoggerInterface].
func (l stripeLog) Warnf(ctx context.Context, format string, v ...any) { l.warn(ctx, format, v) }

// Infof implements [stripe.ContextLeveledLoggerInterface].
func (stripeLog) Infof(context.Context, string, ...any) {}

// Debugf implements [stripe.ContextLeveledLoggerInterface].
func (stripeLog) Debugf(context.Context, string, ...any) {}

func (l stripeLog) warn(ctx context.Context, format string, v []any) {
	l.logger.Warn(ctx, "stripe SDK", slog.String("detail", fmt.Sprintf(format, v...)))
}

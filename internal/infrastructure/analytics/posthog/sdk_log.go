package posthog

import (
	"context"
	"fmt"
	"log/slog"

	posthogsdk "github.com/posthog/posthog-go/v2"

	"github.com/pannpers/go-logging/logging"
)

// sdkLog writes the PostHog SDK's log through the application logger. The
// SDK's default logger writes plain lines to stderr, which are recorded at
// ERROR. The callers handle what fails: an event the SDK gives up is reported to
// the caller that waits for it ([answers]), which may send it again, and a
// feature flag that cannot be resolved takes its default. So the SDK's errors
// and warnings are WARNING here. Its debug entries are dropped, as its default logger drops
// them.
type sdkLog struct{ logger *logging.Logger }

var _ posthogsdk.Logger = sdkLog{}

// Errorf implements [posthogsdk.Logger].
func (l sdkLog) Errorf(format string, args ...any) { l.warn(format, args) }

// Warnf implements [posthogsdk.Logger].
func (l sdkLog) Warnf(format string, args ...any) { l.warn(format, args) }

// Logf implements [posthogsdk.Logger].
func (l sdkLog) Logf(format string, args ...any) {
	l.logger.Info(context.Background(), "posthog SDK", slog.String("detail", fmt.Sprintf(format, args...)))
}

// Debugf implements [posthogsdk.Logger].
func (sdkLog) Debugf(string, ...any) {}

func (l sdkLog) warn(format string, args []any) {
	// The SDK passes no context with its entries.
	l.logger.Warn(context.Background(), "posthog SDK", slog.String("detail", fmt.Sprintf(format, args...)))
}

//go:build vips

package event

import (
	"context"
	"log/slog"

	"github.com/davidbyttow/govips/v2/vips"
	"github.com/pannpers/go-logging/logging"
)

// startVips starts libvips with its messages routed to logger. govips' default
// handler prints every message, informational ones included ("reducev: using
// vector path"), to stderr, which GKE ingests as severity ERROR: each image
// processed would then trip the workload's ERROR-log alert. Only warnings and
// errors reach the logger, at their own severity.
func startVips(logger *logging.Logger) {
	vips.LoggingSettings(func(domain string, level vips.LogLevel, message string) {
		attrs := []slog.Attr{slog.String("domain", domain)}
		switch level {
		case vips.LogLevelError, vips.LogLevelCritical:
			logger.Error(context.Background(), "libvips: "+message, nil, attrs...)
		default:
			logger.Warn(context.Background(), "libvips: "+message, attrs...)
		}
	}, vips.LogLevelWarning)
	vips.Startup(nil)
}

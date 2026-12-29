// Package jobrun starts and ends the run of a scheduled job. A run that did not
// finish its work, whatever stopped it, ends with a non-zero exit code, so
// Kubernetes records its Job as failed and an admin is alerted.
package jobrun

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/pannpers/go-logging/logging"
)

// ErrCircuitBroken is the error of a run that gave up after consecutive
// failures.
var ErrCircuitBroken = errors.New("stopped after consecutive failures")

// Main runs the named job and ends the process with exit code 1 when run
// returns an error. The context of the run ends when the process is asked to
// stop (SIGTERM: the Job reached its time limit or its Pod is evicted).
//
// The CronJobs set backoffLimit: 0, so a failed run is not repeated: the next
// scheduled one goes on.
func Main(logger *logging.Logger, name string, run func(context.Context, *logging.Logger) error) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := run(ctx, logger)
	code := exitCode(ctx, logger, name, err)
	stop()
	if code != 0 {
		os.Exit(code)
	}
}

// Unfinished returns why a run over many items ended before the last one, and
// nil when it reached them all. Call it right after the work: a stop that
// comes later interrupts nothing.
func Unfinished(ctx context.Context, circuitBroken bool) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if circuitBroken {
		return ErrCircuitBroken
	}
	return nil
}

// exitCode logs how the run ended and returns the exit code of the process. A
// stop is no error of the process, so it is logged at WARN; it still leaves the
// work unfinished, so the code is 1.
func exitCode(ctx context.Context, logger *logging.Logger, name string, err error) int {
	if err == nil {
		return 0
	}
	if cause := context.Cause(ctx); cause != nil {
		logger.Warn(ctx, "job interrupted by signal",
			slog.String("job", name),
			slog.String("cause", cause.Error()),
			slog.String("reason", err.Error()),
		)
		return 1
	}
	logger.Error(ctx, name+" job failed", err)
	return 1
}

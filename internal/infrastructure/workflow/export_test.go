package workflow

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-logging/logging"
)

// RetriedByCaller are the entries of DBOS that the runtime writes at WARNING.
var RetriedByCaller = retriedByCaller

// NewEngineLog returns the handler of DBOS's log that writes to h.
func NewEngineLog(h slog.Handler) slog.Handler { return engineLog{h} }

// ShortenStepRetries makes the failed steps of r retry after base, at most
// maxInterval apart, for tests that cannot wait the production intervals. Call
// it before r.Launch.
func ShortenStepRetries(r *Runtime, base, maxInterval time.Duration) {
	r.retry = retryIntervals{base: base, max: maxInterval}
}

// ShortenDrain makes r wait at most timeout for its running steps when it is
// closed, for tests whose step never ends by itself.
func ShortenDrain(r *Runtime, timeout time.Duration) {
	r.drainTimeout = timeout
}

// ShortenShutdown makes r wait at most timeout for DBOS to stop when it is
// closed, for tests of a stop that DBOS does not finish in time.
func ShortenShutdown(r *Runtime, timeout time.Duration) {
	r.shutdownTimeout = timeout
}

// SetClock replaces the clock delete-old-workflows reads, so a test can move
// it forward instead of waiting 30 days.
func SetClock(r *Runtime, now func() time.Time) {
	r.admin.mu.Lock()
	defer r.admin.mu.Unlock()
	r.admin.now = now
}

// SendSignal sends message to the workflow id under topic, for its Recv. No
// process but a test sends a signal.
func SendSignal(c *Client, id, topic, message string) error {
	raw, err := json.Marshal(message)
	if err != nil {
		return err
	}
	return dbos.Send(c.c, id, raw, topic)
}

// Cancel cancels the workflow id, as an admin does with the DBOS tools.
func Cancel(c *Client, id string) error { return dbos.CancelWorkflow(c.c, id) }

// TriggerSchedule runs the named schedule now instead of at its next tick and
// returns the run's workflow id.
func TriggerSchedule(c *Client, name string) (string, error) {
	handle, err := dbos.TriggerSchedule[json.RawMessage](c.c, name)
	if err != nil {
		return "", toAppErr(err, "trigger schedule "+name)
	}
	return handle.GetWorkflowID(), nil
}

// ReportUndelivered runs the undelivered-announcement report of an admin
// reading through pool at the time now, of a worker that runs the workflows
// names, and returns the gauge's value.
func ReportUndelivered(ctx context.Context, logger *logging.Logger, pool *pgxpool.Pool, now time.Time, names ...string) (float64, error) {
	a, err := newAdmin(logger, pool)
	if err != nil {
		return 0, err
	}
	a.now = func() time.Time { return now }
	for _, name := range names {
		a.track(name)
	}
	if err := a.reportUndelivered(ctx); err != nil {
		return 0, err
	}
	return a.undeliveredAge, nil
}

// OldestDeliveryQuery is oldestDeliveryQuery, for a test of its plan.
const OldestDeliveryQuery = oldestDeliveryQuery

// ReadOwnStatusAsBefore makes runs read their status as they did before it
// stopped being a step.
func ReadOwnStatusAsBefore() (restore func()) {
	ownStatusAsBefore = true
	return func() { ownStatusAsBefore = false }
}

// StoredMessage returns the text DBOS would store for err.
func StoredMessage(err error) string { return storable(err).Error() }

// ToAppErr is toAppErr for the tests.
func ToAppErr(err error, msg string) error { return toAppErr(err, msg) }

// ScheduledTimeout exposes scheduledTimeout.
func ScheduledTimeout(scheduled time.Time, timeout time.Duration, now time.Time) time.Duration {
	return scheduledTimeout(scheduled, timeout, now)
}

// RetryDelay is retryDelay with the production intervals.
func RetryDelay(o usecase.StepOptions, try int) time.Duration {
	return retryDelay(o, try, defaultRetryIntervals)
}

package workflow

import (
	"context"
	"log/slog"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	apperrcodes "github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"go.opentelemetry.io/otel/codes"
)

// Runtime runs workflows. Only the workflow worker builds one: register every
// workflow and schedule on it, then call Launch.
type Runtime struct {
	// database runs the transaction steps.
	database *dbos.DataSource
	ctx      dbos.Context
	admin    *admin
	logger   *logging.Logger
	// scheduled holds the scheduled usecase workflows by name, which the
	// one registered scheduled workflow runs (ScheduledWorkflowName).
	scheduled map[string]scheduledRun
	schedules []dbos.ScheduleSpec
	steps     *stepGate
	// retry is read by every run; set it before Launch.
	retry retryIntervals
	// drainTimeout bounds how long Close waits for the running steps.
	drainTimeout time.Duration
	// shutdownTimeout bounds how long Close then waits for DBOS to stop.
	shutdownTimeout time.Duration
}

// The two parts of Close, together within the Deployment's termination grace
// period.
const (
	stepDrainTimeout = 20 * time.Second
	shutdownTimeout  = 10 * time.Second
)

// NewRuntime connects DBOS to the system tables over pool, the process's own
// database pool, and verifies their version (the Atlas migrations create
// them). A database that is not reachable yet is tried again with a fresh
// DBOS context, because a failed one cannot be reused, until startupTimeout.
// It registers the default queue, the in-order queue and the two admin schedules
// (report-workflows-needing-admin and delete-old-workflows).
//
// Ending ctx only aborts these attempts. The runtime it returns runs until
// [Runtime.Close], whatever happens to ctx.
func NewRuntime(ctx context.Context, pool *pgxpool.Pool, logger *logging.Logger) (*Runtime, error) {
	cfg := dbos.Config{
		AppName:            AppName,
		ExecutorID:         ExecutorID,
		ApplicationVersion: ApplicationVersion,
		SystemDBPool:       pool,
		DatabaseSchema:     Schema,
		SkipMigrations:     true,
		Logger:             slog.New(engineLog{logger.Slog().Handler()}),
	}
	dctx, err := newContext(ctx, cfg, logger)
	if err != nil {
		return nil, err
	}
	r := &Runtime{
		ctx:             dctx,
		logger:          logger,
		scheduled:       map[string]scheduledRun{},
		steps:           &stepGate{},
		retry:           defaultRetryIntervals,
		drainTimeout:    stepDrainTimeout,
		shutdownTimeout: shutdownTimeout,
	}
	// The system database is the product database, so a transaction step and
	// its record are one transaction.
	if r.database, err = dbos.NewDataSource(dctx, pool); err != nil {
		return nil, toAppErr(err, "register the product database for transaction steps")
	}
	if _, err := dbos.RegisterQueue(dctx, DefaultQueue); err != nil {
		return nil, toAppErr(err, "register the default workflow queue")
	}
	if err := r.registerWaitedQueue(usecase.InOrderQueue, usecase.InOrderQueueStarts, dbos.WithPartitionConcurrency(1)); err != nil {
		return nil, err
	}
	if r.admin, err = newAdmin(logger, pool); err != nil {
		return nil, err
	}
	if err := r.admin.register(r); err != nil {
		return nil, err
	}
	return r, nil
}

// newContext creates the DBOS context, trying again until startupTimeout or
// until ctx ends.
func newContext(ctx context.Context, cfg dbos.Config, logger *logging.Logger) (dbos.Context, error) {
	deadline := time.Now().Add(startupTimeout)
	for {
		cfg.SystemDBStartupTimeout = time.Until(deadline)
		dctx, err := connect(ctx, cfg)
		if err == nil {
			return dctx, nil
		}
		if ctx.Err() != nil || time.Until(deadline) < startupRetryInterval {
			return nil, toAppErr(err, "connect DBOS to its system tables")
		}
		logger.Warn(ctx, "DBOS could not reach its system tables; trying again",
			slog.String("error", err.Error()),
			slog.Duration("retry_in", startupRetryInterval),
		)
		select {
		case <-ctx.Done():
			return nil, toAppErr(ctx.Err(), "connect DBOS to its system tables")
		case <-time.After(startupRetryInterval):
		}
	}
}

// connect makes one attempt to create a DBOS context, which ctx can abort but
// cannot cancel once it exists. DBOS durably cancels every running workflow
// when a parent of its context is cancelled, and ctx ends on the SIGTERM of a
// redeploy; only [Runtime.Close] may stop the context, which leaves the
// workflows PENDING for the next worker.
func connect(ctx context.Context, cfg dbos.Config) (dbos.Context, error) {
	base, abort := context.WithCancelCause(context.WithoutCancel(ctx))
	stopAbort := context.AfterFunc(ctx, func() { abort(context.Cause(ctx)) })
	dctx, err := dbos.NewContext(base, cfg)
	if err != nil {
		stopAbort()
		abort(err)
		return nil, err
	}
	if !stopAbort() {
		// ctx ended while connecting, so the context is already cancelled and
		// nothing has run on it.
		_ = dbos.Shutdown(dctx, 0)
		return nil, ctx.Err()
	}
	return dctx, nil
}

// Launch applies the schedules of RegisterSchedule, starts the queue runners
// and the schedules and recovers the workflows the previous worker left. The
// worker is ready once it returns.
func (r *Runtime) Launch() error {
	if len(r.schedules) > 0 {
		dbos.RegisterWorkflow(r.ctx, r.runScheduled, dbos.WithWorkflowName(ScheduledWorkflowName))
		r.admin.track(ScheduledWorkflowName)
		if err := dbos.ApplySchedules(r.ctx, r.schedules); err != nil {
			return toAppErr(err, "apply the usecase workflow schedules")
		}
	}
	return toAppErr(dbos.Launch(r.ctx), "launch the workflow runtime")
}

// Close stops running workflows, within the Deployment's termination grace
// period, and then closes the database pool NewRuntime was given: DBOS closes
// the system database pool even when it did not create it. Register it in a
// shutdown phase before the database's.
//
// It first starts no further step and waits up to 20 seconds for the running
// ones to be recorded, then stops DBOS within 10 seconds. A workflow
// interrupted here is recovered by the next Launch; a step that outlasted the
// wait runs again.
//
// A step that goes on after its context ended keeps DBOS from stopping in time.
// That is no failure of the stop, since the next worker runs the step again, so
// Close logs it at WARNING and returns nil. It returns the error of a stop that
// times out while no step runs: something else hangs.
func (r *Runtime) Close() error {
	if !r.steps.drain(r.drainTimeout) {
		r.logger.Warn(context.Background(), "workflow steps were still running at the stop; they run again in the next worker",
			slog.Duration("waited", r.drainTimeout))
	}
	err := dbos.Shutdown(r.ctx, r.shutdownTimeout)
	if err != nil && !r.steps.idle() {
		r.logger.Warn(context.Background(), "a workflow step went on after the stop cancelled it; it runs again in the next worker",
			slog.String("error", err.Error()))
		return nil
	}
	return toAppErr(err, "shut down the workflow runtime")
}

// RegisterQueue registers the named queue, running at most concurrency of its
// workflows at once across workers. Its settings live only here: the next
// start of the worker overwrites any change made at runtime.
func (r *Runtime) RegisterQueue(name string, concurrency int) error {
	_, err := dbos.RegisterQueue(r.ctx, name, dbos.WithGlobalConcurrency(concurrency))
	return toAppErr(err, "register the workflow queue "+name)
}

// RegisterRateLimitedQueue registers the named queue, starting at most limit
// of its workflows in each period across workers, however many are still
// running. Its settings live only here, as for [Runtime.RegisterQueue].
//
// The queue is read about once a second, DBOS's default. With a period of one
// second about every other read still counts the starts of the read before it
// and starts nothing, so the queue starts about 70% of limit; a slightly
// shorter period reaches it ([usecase.DeliveryQueuePeriod]).
//
// On a queue that [usecase.RunsInOrder] names, the workflows of one key also run
// one after the other; the limit is over all keys.
func (r *Runtime) RegisterRateLimitedQueue(name string, limit int, period time.Duration) error {
	opts := []dbos.QueueOption{dbos.WithRateLimiter(&dbos.RateLimiter{Limit: limit, Period: period})}
	if usecase.RunsInOrder(name) {
		opts = append(opts, dbos.WithPartitionConcurrency(1))
	}
	_, err := dbos.RegisterQueue(r.ctx, name, opts...)
	return toAppErr(err, "register the workflow queue "+name)
}

// waitedQueuePollingInterval is how often a queue whose workflows a person
// waits for is read; DBOS's default is 1 s. Each read is a transaction, also
// when the queue is empty, and production's database, the smallest Cloud SQL
// tier, has little processor time to spare. A queue nobody waits for keeps the
// default.
const waitedQueuePollingInterval = 200 * time.Millisecond

// RegisterWaitedQueue registers the named queue of workflows a person waits
// for, starting at most starts of them in a second across workers, however many
// are still running. Its settings live only here, as for [Runtime.RegisterQueue].
func (r *Runtime) RegisterWaitedQueue(name string, starts int) error {
	return r.registerWaitedQueue(name, starts)
}

func (r *Runtime) registerWaitedQueue(name string, starts int, opts ...dbos.QueueOption) error {
	_, err := dbos.RegisterQueue(r.ctx, name, append(opts,
		dbos.WithRateLimiter(&dbos.RateLimiter{Limit: starts, Period: time.Second}),
		dbos.WithQueueBasePollingInterval(waitedQueuePollingInterval))...)
	return toAppErr(err, "register the workflow queue "+name)
}

// Start enqueues the named workflow once per id, as [Client.Start] does, for
// a step of a scheduled workflow that starts others.
func (r *Runtime) Start(ctx context.Context, workflow, id string, input any, opts ...usecase.StartOption) error {
	return start(r.ctx, ctx, false, workflow, id, input, opts...)
}

// registered adapts a usecase workflow method to DBOS. Each is registered as
// a configured instance named after the workflow: DBOS identifies a workflow
// function by its symbol, and every adapter shares one symbol per type pair,
// so the name is what tells them apart (dbos.WithInstance).
type registered[In, Out any] struct {
	name string
	// root is the runtime's context, which belongs to no run: a read through
	// it records no step.
	root     dbos.Context
	steps    *stepGate
	database *dbos.DataSource
	// retry points at the Runtime's intervals, which may be set after Register.
	retry *retryIntervals
	fn    func(context.Context, usecase.Flow, In) (Out, error)
}

// ConfigName implements dbos.ConfiguredInstance.
func (w *registered[In, Out]) ConfigName() string { return w.name }

// run is the DBOS workflow function: it starts the run span and calls the
// usecase with a Flow of this run.
func (w *registered[In, Out]) run(ctx dbos.Context, in In) (Out, error) {
	status, err := ownStatus(ctx, w.root)
	if err != nil {
		return *new(Out), err
	}
	var announced map[string]string
	if a, ok := any(in).(entity.Announcement); ok {
		announced = a.Trace
	}
	spanCtx, span := startRunSpan(ctx, status, announced)
	defer span.End()
	out, err := w.fn(spanCtx, &flow{run: ctx, steps: w.steps, database: w.database, retry: *w.retry, attempts: status.Attempts}, in)
	if err != nil {
		kept := storable(err)
		span.RecordError(kept)
		span.SetStatus(codes.Error, kept.Error())
	}
	return out, storable(err)
}

// ownStatusPatch guards the unrecorded status read: a run started before it
// holds the listing as its first step, and keeps reading that record.
const ownStatusPatch = "own-status-unrecorded"

// ownStatusAsBefore makes a run read its status as before [ownStatusPatch].
// It is a variable only so that a test can make such a run (export_test.go).
var ownStatusAsBefore = false

// ownStatus reads the status of the running workflow: its trace attributes
// and how many times it has been run. The read is made through root, so it is
// not a step and a resumed run sees its current attempt count.
func ownStatus(ctx, root dbos.Context) (dbos.WorkflowStatus, error) {
	id, err := dbos.GetWorkflowID(ctx)
	if err != nil {
		return dbos.WorkflowStatus{}, toAppErr(err, "read the workflow id")
	}
	reader := ctx
	if !ownStatusAsBefore {
		unrecorded, err := dbos.Patch(ctx, ownStatusPatch)
		if err != nil {
			return dbos.WorkflowStatus{}, toAppErr(err, "workflow patch "+ownStatusPatch)
		}
		if unrecorded {
			reader = root
		}
	}
	statuses, err := dbos.ListWorkflows(reader,
		dbos.WithFilterWorkflowIDs(id),
		dbos.WithFilterLoadInput(false),
		dbos.WithFilterLoadOutput(false),
	)
	if err != nil {
		return dbos.WorkflowStatus{}, toAppErr(err, "read the workflow status")
	}
	if len(statuses) != 1 {
		return dbos.WorkflowStatus{ID: id}, nil
	}
	return statuses[0], nil
}

// Register registers fn as the workflow name. Call it before Launch, with the
// same names on every start: a stored workflow is resumed by its name.
func Register[In, Out any](r *Runtime, name string, fn func(context.Context, usecase.Flow, In) (Out, error)) {
	w := &registered[In, Out]{name: name, root: r.ctx, steps: r.steps, database: r.database, retry: &r.retry, fn: fn}
	r.admin.track(name)
	dbos.RegisterWorkflow(r.ctx, w.run, dbos.WithInstance(w), dbos.WithWorkflowName(name))
}

// RegisterSchedule registers fn as the workflow name, run by its schedule
// at the times of the cron expression (with seconds) and given the time of
// the run. Call it before Launch, with the same names on every start.
//
// A run is not sampled for tracing: one that finds nothing to do records no
// span, while its log lines still carry a trace id. Each workflow it starts
// is a trace of its own (design "Traces: a schedule run that finds no sale
// records nothing").
//
// DBOS cannot schedule a workflow registered as a configured instance, so
// every schedule runs the one workflow ScheduledWorkflowName, which calls fn
// by the name the schedule carries. Its runs are named
// sched-<name>-<time of the run>.
func RegisterSchedule[Out any](r *Runtime, name, cron string, timeout time.Duration, fn func(context.Context, usecase.Flow, time.Time) (Out, error)) {
	r.scheduled[name] = scheduledRun{timeout: timeout, fn: func(ctx dbos.Context, at time.Time) (any, error) {
		return fn(unsampledContext(ctx), &flow{run: ctx, untraced: true, steps: r.steps, database: r.database, retry: r.retry}, at)
	}}
	r.schedules = append(r.schedules, dbos.ScheduleSpec{
		ScheduleName: name,
		Schedule:     cron,
		WorkflowName: ScheduledWorkflowName,
		Context:      name,
	})
}

// scheduledRun is a scheduled usecase workflow with the time one run may take.
type scheduledRun struct {
	timeout time.Duration
	fn      func(dbos.Context, time.Time) (any, error)
}

// runScheduled is the DBOS workflow of every schedule: it runs the scheduled
// usecase workflow the schedule names, at the run's time.
func (r *Runtime) runScheduled(ctx dbos.Context, in dbos.ScheduledWorkflowInput) (any, error) {
	name, err := dbos.DecodeScheduleContext[string](in)
	if err != nil {
		return nil, toAppErr(err, "read the schedule of the run")
	}
	run, ok := r.scheduled[name]
	if !ok {
		return nil, apperr.New(apperrcodes.NotFound, "no scheduled workflow is registered as "+name)
	}
	// DBOS cannot store a deadline on a scheduled run, so the run ends itself:
	// a step that still fails then ends the run in error, which is reported for
	// an admin. The deadline is counted from the scheduled time, so a run that
	// a restarted worker recovers does not get a fresh timeout.
	ctx, cancel := dbos.WithTimeout(ctx, scheduledTimeout(in.ScheduledTime, run.timeout, time.Now()))
	defer cancel()
	return run.fn(ctx, in.ScheduledTime)
}

// scheduledTimeout is the time a scheduled run has left at now: its timeout
// counted from its scheduled time, never negative.
func scheduledTimeout(scheduled time.Time, timeout time.Duration, now time.Time) time.Duration {
	return max(scheduled.Add(timeout).Sub(now), 0)
}

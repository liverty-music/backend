package workflow

import (
	"context"
	"errors"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/usecase"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

var _ usecase.Flow = (*flow)(nil)

// flow is the usecase.Flow of one workflow run.
type flow struct {
	// run is the DBOS context of the run. A context a usecase derives from it
	// (a span, context.WithoutCancel) is turned back into a DBOS context by
	// dbosContext.
	run dbos.Context
	// untraced is set in a scheduled run: a workflow it starts does not
	// continue the run's trace but begins its own.
	untraced bool
	// steps is the gate of the Runtime the run is in.
	steps *stepGate
	// database runs the transaction steps, on the product database, which
	// also holds DBOS's tables.
	database *dbos.DataSource
	// retry are the waits between the tries of a failed step.
	retry retryIntervals
	// attempts is how many times the run has been executed, this one
	// included (the status read when it started).
	attempts int
}

// Resumed implements [usecase.Flow].
func (f *flow) Resumed() bool { return f.attempts > 1 }

// dbosContext returns ctx as a DBOS context of this run, so values and
// cancellation the usecase added to ctx apply to the call.
func (f *flow) dbosContext(ctx context.Context) dbos.Context {
	if d, ok := ctx.(dbos.Context); ok {
		return d
	}
	return dbos.From(f.run, ctx)
}

// Step runs fn as a DBOS step with the step defaults, in a span named after
// the step. A stopping worker starts no attempt and waits for the running
// ones to be recorded ([Runtime.Close]).
func (f *flow) Step(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	o := usecase.NewStepOptions(opts...)
	gate := &gatedStep{steps: f.steps, name: name, maxTries: o.MaxTries}
	defer gate.recorded()
	out, err := dbos.RunAsStep(f.dbosContext(ctx), func(stepCtx context.Context) ([]byte, error) {
		return gate.attempt(stepCtx, stepCtx, fn)
	}, stepOptions(name, o, f.retry)...)
	return out, toAppErr(err, "workflow step "+name)
}

// Transaction runs fn as a step whose writes to the product database commit
// together with the record of the step. The queries of fn's context run on the
// step's transaction.
//
// DBOS waits between the tries of a step inside its transaction, so a try that
// failed for a while is recorded as a step of its own, and the run waits
// outside any transaction before the next. A conflict or a lost connection is
// tried again by DBOS in a new transaction without a record.
func (f *flow) Transaction(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	o := usecase.NewStepOptions(opts...)
	for try := 1; ; try++ {
		out, err := f.transact(ctx, name, fn)
		err = restored(err)
		if !isTransient(err) || try == o.MaxTries {
			return out, toAppErr(err, "workflow transaction "+name)
		}
		if _, err := dbos.Sleep(f.dbosContext(ctx), retryDelay(o, try, f.retry)); err != nil {
			return nil, toAppErr(err, "wait to try the transaction "+name+" again")
		}
	}
}

// transact makes one try of a transaction step.
func (f *flow) transact(ctx context.Context, name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
	gate := &gatedStep{steps: f.steps, name: name, maxTries: 1}
	defer gate.recorded()
	return dbos.RunAsTransaction(f.dbosContext(ctx), f.database, func(stepCtx context.Context, tx dbos.Tx) ([]byte, error) {
		return gate.attempt(stepCtx, rdb.WithStepTx(stepCtx, dbos.PgxTx(tx)), fn)
	}, dbos.WithStepName(name))
}

// gatedStep holds the stop gate of one step.
type gatedStep struct {
	steps    *stepGate
	name     string
	maxTries int
	tries    int
	// entered is held from an attempt until DBOS has recorded its result,
	// which it does after the function returns.
	entered bool
}

func (g *gatedStep) recorded() {
	if g.entered {
		g.steps.leave()
	}
}

// attempt runs fn once with fnCtx, in the step's span. stepCtx is the context
// DBOS gave the attempt.
func (g *gatedStep) attempt(stepCtx, fnCtx context.Context, fn func(context.Context) ([]byte, error)) (_ []byte, attemptErr error) {
	if !g.entered {
		if !g.steps.enter() {
			// The worker is stopping: the step stays unrecorded and the
			// next worker runs it.
			<-stepCtx.Done()
			return nil, stepCtx.Err()
		}
		g.entered = true
	}
	g.tries++
	defer func() {
		// A step waiting to be tried again is not running. After the last
		// try DBOS still records the failure, so the gate is kept.
		if isTransient(attemptErr) && (g.maxTries == 0 || g.tries < g.maxTries) {
			g.steps.leave()
			g.entered = false
		}
	}()
	d, ok := stepCtx.(dbos.Context)
	if !ok {
		return fn(fnCtx)
	}
	stepID, err := dbos.GetStepID(d)
	if err != nil {
		return nil, err
	}
	spanCtx, span := startStepSpan(fnCtx, g.name, stepID)
	defer span.End()
	out, err := fn(spanCtx)
	if err != nil {
		kept := storable(err)
		span.RecordError(kept)
		span.SetStatus(codes.Error, kept.Error())
	}
	return out, storable(err)
}

// Start enqueues the named workflow, checkpointed as a step of this run.
func (f *flow) Start(ctx context.Context, workflow, id string, input any, opts ...usecase.StartOption) error {
	traceCtx := ctx
	if f.untraced {
		traceCtx = trace.ContextWithSpanContext(ctx, trace.SpanContext{})
	}
	return start(f.dbosContext(ctx), traceCtx, true, workflow, id, input, opts...)
}

// Recv waits for a message on topic, up to timeout. The wait is durable: a
// resumed run waits only for what is left of it.
func (f *flow) Recv(ctx context.Context, topic string, timeout time.Duration) ([]byte, bool, error) {
	msg, err := dbos.Recv[[]byte](f.dbosContext(ctx), topic, timeout)
	if errors.Is(err, dbos.ErrTimeout) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, toAppErr(err, "workflow receive "+topic)
	}
	return msg, true, nil
}

// Patched reports whether this run takes the steps added under name.
func (f *flow) Patched(ctx context.Context, name string) (bool, error) {
	patched, err := dbos.Patch(f.dbosContext(ctx), name)
	return patched, toAppErr(err, "workflow patch "+name)
}

// DeprecatePatch replaces Patched(name) once no run started before the patch
// is left.
func (f *flow) DeprecatePatch(ctx context.Context, name string) error {
	return toAppErr(dbos.DeprecatePatch(f.dbosContext(ctx), name), "workflow deprecate patch "+name)
}

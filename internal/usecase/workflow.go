package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// Flow is the durable workflow a usecase workflow method runs in. A workflow
// method has the shape func(ctx context.Context, f Flow, in In) (Out, error)
// and is registered by a stable name in internal/infrastructure/workflow.
//
// A workflow survives a stopped process: on the next start it continues after
// its last completed step, and a completed step returns its recorded result
// instead of running again. The rules that keep a resumed run equal to the
// first one are in backend/AGENTS.md, "Durable workflows".
type Flow interface {
	// Step runs fn once to completion; a resumed run returns the recorded result.
	// A step that fails with Unavailable or DeadlineExceeded is tried again,
	// after 1 second and then at doubling intervals of at most an hour, until
	// the workflow's deadline; opts change that policy.
	Step(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...StepOption) ([]byte, error)
	// Transaction is Step for fn that writes only the product database: what fn
	// writes through the repositories, with the context it is given, is
	// committed together with the record of the step, so it happens once. A
	// failed fn leaves nothing written. fn must not call another service.
	Transaction(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...StepOption) ([]byte, error)
	// Start starts the named workflow with input, once per id; opts set the deadline, delay and queue.
	Start(ctx context.Context, workflow, id string, input any, opts ...StartOption) error
	// Recv waits for a signal sent to this workflow, up to timeout. The bool is
	// false when the timeout passed without one.
	Recv(ctx context.Context, topic string, timeout time.Duration) ([]byte, bool, error)
	// Patched reports whether this run takes the steps added under name.
	Patched(ctx context.Context, name string) (bool, error)
	// DeprecatePatch replaces Patched(name) once no run started before the
	// patch is left: runs that recorded the patch still replay, and the next
	// change removes the call.
	DeprecatePatch(ctx context.Context, name string) error
	// Resumed reports whether this execution of the run is not its first: the
	// process stopped and the run was taken up again. A step that ran when the
	// process stopped may have had its effect, and DBOS runs it again at once.
	// It is read without recording it, so a resumed run sees its current
	// count, and it is not a step.
	Resumed() bool
}

// ErrWorkflowFailed marks an error of Workflows.Await as the failure the
// awaited run ended with, which carries the run's own apperr code. An error
// without it is the wait's: it timed out, or the run could not be read.
var ErrWorkflowFailed = errors.New("workflow run failed")

// Workflows starts, signals and waits for workflows from outside a workflow
// (API handlers, jobs). These callers never run a workflow
// themselves; the workflow worker does.
type Workflows interface {
	// Start starts the named workflow with input, once per id: starting an id
	// that exists returns without starting a second run.
	Start(ctx context.Context, workflow, id string, input any, opts ...StartOption) error
	// Send sends message to the workflow id under topic, for its Recv.
	Send(ctx context.Context, id, topic string, message any) error
	// Await waits up to timeout for the workflow id to end and decodes its
	// result into out. It fails with DeadlineExceeded when the timeout passes,
	// and with the run's failure, marked ErrWorkflowFailed, when the run ended
	// with an error.
	Await(ctx context.Context, id string, timeout time.Duration, out any) error
	// Cancel stops a workflow that has not started yet and reports whether it did;
	// false means it already started or ended.
	Cancel(ctx context.Context, id string) (bool, error)
}

// WorkflowStarter starts workflows, for a usecase that does no more with them.
// [Workflows] and the workflow worker's runtime satisfy it.
type WorkflowStarter interface {
	// Start is [Workflows.Start].
	Start(ctx context.Context, workflow, id string, input any, opts ...StartOption) error
}

// StartOptions are the settings of one Start; build them with NewStartOptions.
type StartOptions struct {
	// Deadline is when the workflow stops and is reported for an admin if it
	// has not ended.
	Deadline time.Time
	// Timeout is how long after it starts running (after its Delay) the
	// workflow may take, with the same end as Deadline. Every workflow has a
	// Deadline or a Timeout; Start refuses one without.
	Timeout time.Duration
	// Delay is how long the workflow waits before it starts.
	Delay time.Duration
	// Queue is the queue the workflow runs on. Empty means the default queue.
	Queue string
	// Priority orders the workflows that wait on one queue: the lowest starts
	// first, and of equal ones the oldest. Zero, the default, is the lowest.
	Priority uint
	// PartitionKey is the key the queue runs the workflow in order of. A queue
	// [RunsInOrder] names needs one, or its workflow would never run, and no
	// other queue takes one; Start refuses both.
	PartitionKey string
}

// StartOption sets one of the StartOptions.
type StartOption func(*StartOptions)

// WithDeadline sets the time by which the workflow must end. The deadline is
// stored with the workflow, so it holds across restarts.
func WithDeadline(deadline time.Time) StartOption {
	return func(o *StartOptions) { o.Deadline = deadline }
}

// WithTimeout sets how long the workflow may run once it starts, so a caller
// that has no clock, or that must not read it in a workflow body, still gives
// the workflow an end. The deadline is stored with the workflow, so it holds
// across restarts.
func WithTimeout(d time.Duration) StartOption {
	return func(o *StartOptions) { o.Timeout = d }
}

// Timeouts of the workflows that have no deadline of their own: an email or a
// push is tried for a day, a workflow that moves money for a week.
const (
	messageTimeout = 24 * time.Hour
	moneyTimeout   = 7 * 24 * time.Hour
)

// How long a run of a scheduled workflow may take. The runs of a schedule that
// fires every minute or every five minutes can take an hour, because a run
// that ends in error is reported for an admin and a database failover lasts
// longer than a minute; the next run does the same work.
const (
	ScheduleTimeoutHourly = time.Hour
	ScheduleTimeoutDaily  = 24 * time.Hour
)

// WithDelay starts the workflow after d instead of at once.
func WithDelay(d time.Duration) StartOption {
	return func(o *StartOptions) { o.Delay = d }
}

// WithQueue runs the workflow on the named queue.
func WithQueue(name string) StartOption {
	return func(o *StartOptions) { o.Queue = name }
}

// WithPriority starts the workflow after those of a lower priority that wait on
// the same queue.
func WithPriority(p uint) StartOption {
	return func(o *StartOptions) { o.Priority = p }
}

// InOrderQueue is the queue of the workflows that must not overlap for one
// subject. Those started with the same key run one after the other, in the
// order of their starts, and those of different keys at the same time.
const InOrderQueue = "in-order"

// InOrderQueueStarts is how many workflows of [InOrderQueue] start in a second
// over all keys, limited as [PaymentQueueStarts]. A workflow that waits for its
// next try holds up only those of its own key.
const InOrderQueueStarts = 10

// InOrderOf runs the workflow on [InOrderQueue], after the workflows started
// before it with the same key: the id of the subject that must see one change
// at a time.
func InOrderOf(key string) StartOption { return InOrderOn(InOrderQueue, key) }

// InOrderOn is [InOrderOf] on a queue of its own, one that [RunsInOrder] names.
func InOrderOn(queue, key string) StartOption {
	return func(o *StartOptions) { o.Queue, o.PartitionKey = queue, key }
}

// RunsInOrder reports whether the workflows of queue run in order of a key.
func RunsInOrder(queue string) bool {
	return queue == InOrderQueue || queue == TicketSaleSearchQueue
}

// NewStartOptions applies opts in order.
func NewStartOptions(opts ...StartOption) StartOptions {
	var o StartOptions
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// StepOptions are the retry settings of one step; build them with
// NewStepOptions.
type StepOptions struct {
	// RetryInterval is the wait before the first retry; zero means 1 second.
	// The waits after it double.
	RetryInterval time.Duration
	// MaxTries limits the tries, the first included; zero means no limit but
	// the workflow's deadline. A stopped process starts counting again.
	MaxTries int
	// MaxInterval is the longest wait between two tries; zero takes the
	// engine's default.
	MaxInterval time.Duration
}

// StepOption sets one of the StepOptions.
type StepOption func(*StepOptions)

// WithRetryInterval sets the wait before the first retry of the step.
func WithRetryInterval(d time.Duration) StepOption {
	return func(o *StepOptions) { o.RetryInterval = d }
}

// WithMaxInterval limits the wait between two tries of the step, which
// otherwise grows up to the engine's limit (an hour).
func WithMaxInterval(d time.Duration) StepOption {
	return func(o *StepOptions) { o.MaxInterval = d }
}

// WithMaxTries limits the tries of the step, the first included.
func WithMaxTries(n int) StepOption {
	return func(o *StepOptions) { o.MaxTries = n }
}

// NewStepOptions applies opts in order.
func NewStepOptions(opts ...StepOption) StepOptions {
	var o StepOptions
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// emailRetryInterval is the first wait of a send of an email: at least one
// minute after DBOS shortens it by up to 5 percent.
const emailRetryInterval = 64 * time.Second

// Step runs fn as the step name of f and returns its result, recorded as JSON.
func Step[R any](ctx context.Context, f Flow, name string, fn func(context.Context) (R, error), opts ...StepOption) (R, error) {
	var out R
	raw, err := f.Step(ctx, name, func(ctx context.Context) ([]byte, error) {
		v, err := fn(ctx)
		if err != nil {
			return nil, err
		}
		return json.Marshal(v)
	}, opts...)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, apperr.Wrap(err, codes.Internal, "decode the result of step "+name)
	}
	return out, nil
}

// Transaction runs fn as the transaction step name of f and returns its
// result, recorded as JSON.
func Transaction[R any](ctx context.Context, f Flow, name string, fn func(context.Context) (R, error), opts ...StepOption) (R, error) {
	return Step(ctx, transactionSteps{f}, name, fn, opts...)
}

// transactionSteps is a Flow whose steps are transactions.
type transactionSteps struct{ Flow }

// Step implements [Flow] with a transaction.
func (t transactionSteps) Step(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...StepOption) ([]byte, error) {
	return t.Transaction(ctx, name, fn, opts...)
}

// callerWait is how long a call from an app waits for the workflow it started.
// It ends before the 10 seconds after which the apps give up on a call.
const callerWait = 8 * time.Second

// awaitForCaller waits up to [callerWait] for the workflow id to end and
// returns its result. When the wait ends first, it fails with Unavailable and
// stillRunning as the message, and the workflow goes on.
func awaitForCaller[R any](ctx context.Context, w Workflows, id, stillRunning string) (R, error) {
	return awaitWithin[R](ctx, w, id, callerWait, stillRunning)
}

// awaitWithin is [awaitForCaller] for a call that has only wait left.
func awaitWithin[R any](ctx context.Context, w Workflows, id string, wait time.Duration, stillRunning string) (R, error) {
	result, err := Await[R](ctx, w, id, wait)
	if errors.Is(err, apperr.ErrDeadlineExceeded) && !errors.Is(err, ErrWorkflowFailed) {
		return result, apperr.Wrap(err, codes.Unavailable, stillRunning, slog.String("workflow_id", id))
	}
	return result, err
}

// Await waits up to timeout for the workflow id to end and returns its result.
func Await[R any](ctx context.Context, w Workflows, id string, timeout time.Duration) (R, error) {
	var out R
	err := w.Await(ctx, id, timeout, &out)
	return out, err
}

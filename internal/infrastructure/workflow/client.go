package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

var _ usecase.Workflows = (*Client)(nil)

// Client starts, signals and awaits workflows without running them. API
// servers, event consumers and jobs use it; it never calls Launch, so no
// process but the worker recovers or runs a workflow, and cancelling a request
// context can never cancel a workflow.
type Client struct {
	c    dbos.Client
	pool *pgxpool.Pool
}

// NewClient connects a DBOS client to the system tables over pool, the
// process's own database pool.
func NewClient(ctx context.Context, pool *pgxpool.Pool, logger *logging.Logger) (*Client, error) {
	c, err := dbos.NewClient(ctx, dbos.ClientConfig{
		AppName:                AppName,
		SystemDBPool:           pool,
		DatabaseSchema:         Schema,
		Logger:                 logger.Slog(),
		SystemDBStartupTimeout: startupTimeout,
	})
	if err != nil {
		return nil, toAppErr(err, "connect the workflow client")
	}
	return &Client{c: c, pool: pool}, nil
}

// Close releases the client and closes the database pool NewClient was given
// (DBOS closes the system database pool even when it did not create it), so
// it belongs in a shutdown phase before the database's.
func (c *Client) Close() error {
	return toAppErr(dbos.Shutdown(c.c, 10*time.Second), "close the workflow client")
}

// Start enqueues the named workflow once per id.
func (c *Client) Start(ctx context.Context, workflow, id string, input any, opts ...usecase.StartOption) error {
	return start(c.c, ctx, false, workflow, id, input, opts...)
}

// start enqueues the named workflow on c, a client or a running workflow
// (where the enqueue is checkpointed as a step). Starting an id that exists
// returns without a second run (DBOS's default id-reuse policy). traceCtx
// carries the caller's trace context into the workflow's attributes.
//
// inRun is true for a start made by a running workflow. A resumed run has to
// make the same enqueue again to read its record, whatever the time, so a
// deadline that has passed does not end it: a run started for the first time
// after its deadline is stopped at once and reported for an admin.
func start(c dbos.Client, traceCtx context.Context, inRun bool, workflow, id string, input any, opts ...usecase.StartOption) error {
	o := usecase.NewStartOptions(opts...)
	queue := o.Queue
	if queue == "" {
		queue = DefaultQueue
	}
	// DBOS enqueues a workflow without the partition key its queue needs, and
	// never runs it.
	if (queue == usecase.InOrderQueue) != (o.PartitionKey != "") {
		return apperr.New(codes.InvalidArgument, "workflow "+workflow+" needs a partition key on the queue "+usecase.InOrderQueue+" and on no other")
	}
	enqueueOpts := []dbos.EnqueueOption{
		dbos.WithEnqueueWorkflowID(id),
		dbos.WithEnqueueApplicationVersion(ApplicationVersion),
		// Usecase workflows are registered as instances named after the workflow.
		dbos.WithEnqueueConfigName(workflow),
	}
	if attrs := traceAttributes(traceCtx); attrs != nil {
		enqueueOpts = append(enqueueOpts, dbos.WithEnqueueAttributes(attrs))
	}
	if o.PartitionKey != "" {
		enqueueOpts = append(enqueueOpts, dbos.WithEnqueueQueuePartitionKey(o.PartitionKey))
	}
	if o.Delay > 0 {
		enqueueOpts = append(enqueueOpts, dbos.WithEnqueueDelay(o.Delay))
	}
	if o.Deadline.IsZero() && o.Timeout <= 0 {
		return apperr.New(codes.InvalidArgument, "workflow "+workflow+" has no deadline")
	}
	if o.Timeout > 0 {
		// DBOS counts the timeout from the dequeue, which follows the delay.
		enqueueOpts = append(enqueueOpts, dbos.WithEnqueueTimeout(o.Timeout))
	} else {
		// DBOS counts an enqueue timeout from the dequeue, which follows the
		// delay; the queue picks a workflow up within a second, so the stored
		// deadline lands at most that much after the one asked for.
		timeout := time.Until(o.Deadline) - o.Delay
		if timeout <= 0 {
			if !inRun {
				return apperr.New(codes.InvalidArgument, "workflow deadline already passed")
			}
			timeout = time.Millisecond
		}
		enqueueOpts = append(enqueueOpts, dbos.WithEnqueueTimeout(timeout))
	}
	_, err := dbos.Enqueue[any, any](c, queue, workflow, input, enqueueOpts...)
	return toAppErr(err, "start workflow "+workflow)
}

// Send sends message, JSON-encoded, to the workflow id under topic.
func (c *Client) Send(ctx context.Context, id, topic string, message any) error {
	raw, err := json.Marshal(message)
	if err != nil {
		return apperr.Wrap(err, codes.InvalidArgument, "encode the workflow message")
	}
	return toAppErr(dbos.Send(c.c, id, raw, topic), "send to workflow "+id)
}

// Await waits up to timeout for the workflow id to end and decodes its result
// into out.
func (c *Client) Await(ctx context.Context, id string, timeout time.Duration, out any) error {
	handle, err := dbos.RetrieveWorkflow[json.RawMessage](c.c, id)
	if err != nil {
		return toAppErr(err, "find workflow "+id)
	}
	raw, err := handle.GetResult(dbos.WithHandleTimeout(timeout), dbos.WithHandlePollingInterval(awaitPollingInterval))
	if _, ok := errors.AsType[*runFailure](err); ok {
		return fmt.Errorf("workflow %s: %w: %w", id, usecase.ErrWorkflowFailed, err)
	}
	if err != nil {
		return toAppErr(err, "await workflow "+id)
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return apperr.Wrap(err, codes.Internal, "decode the result of workflow "+id)
	}
	return nil
}

// cancelNotStartedQuery deletes a workflow that is still waiting to start, in
// one statement, so a queue runner that dequeues it at the same moment either
// sees it gone or has already moved it to PENDING. DBOS's CancelWorkflow also
// stops running workflows and leaves them CANCELLED, which the admin report
// would page about; a workflow that never started has nothing to report.
const cancelNotStartedQuery = `DELETE FROM dbos.workflow_status
WHERE workflow_uuid = $1 AND status IN ('ENQUEUED', 'DELAYED')`

// Cancel deletes the workflow id if it has not started yet and reports
// whether it did. Starting the id again afterwards starts a new run.
func (c *Client) Cancel(ctx context.Context, id string) (bool, error) {
	tag, err := c.pool.Exec(ctx, cancelNotStartedQuery, id)
	if err != nil {
		return false, apperr.Wrap(err, codes.Internal, "cancel workflow "+id)
	}
	return tag.RowsAffected() == 1, nil
}

// List returns the workflows in the given statuses (all when none), newest
// first, at most limit of them.
func (c *Client) List(ctx context.Context, limit int, statuses ...string) ([]dbos.WorkflowStatus, error) {
	opts := []dbos.ListWorkflowsOption{
		dbos.WithFilterSortDesc(),
		dbos.WithFilterLimit(limit),
		dbos.WithFilterLoadInput(false),
		dbos.WithFilterLoadOutput(false),
	}
	if len(statuses) > 0 {
		types := make([]dbos.WorkflowStatusType, len(statuses))
		for i, s := range statuses {
			types[i] = dbos.WorkflowStatusType(s)
		}
		opts = append(opts, dbos.WithFilterStatus(types...))
	}
	list, err := dbos.ListWorkflows(c.c, opts...)
	return list, toAppErr(err, "list workflows")
}

// Steps returns the recorded steps of the workflow id, with their outputs and
// errors.
func (c *Client) Steps(ctx context.Context, id string) ([]dbos.StepInfo, error) {
	steps, err := dbos.GetWorkflowSteps(c.c, id)
	return steps, toAppErr(err, "list the steps of workflow "+id)
}

// Resume runs the workflow id again from its last completed step, under the
// same id, once its cause is fixed. DBOS resumes no workflow that ended
// successfully or in an error, and reports no failure when asked to, so Resume
// fails with FailedPrecondition for one: [Client.Fork] runs it again. A run
// of a workflow that belongs on a queue goes back on it (rerunQueue).
func (c *Client) Resume(ctx context.Context, id string) error {
	found, err := dbos.ListWorkflows(c.c, dbos.WithFilterWorkflowIDs(id),
		dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	if err != nil {
		return toAppErr(err, "find workflow "+id)
	}
	if len(found) == 0 {
		return apperr.New(codes.NotFound, "no workflow has the id "+id)
	}
	if s := found[0].Status; s == dbos.WorkflowStatusError || s == dbos.WorkflowStatusSuccess {
		return apperr.New(codes.FailedPrecondition,
			"workflow "+id+" ended in "+string(s)+" and cannot be resumed; fork it from the step to run again")
	}
	var opts []dbos.ResumeWorkflowOption
	if queue := rerunQueue(found[0]); queue != "" {
		// Without it DBOS resumes the run on its internal queue, outside the
		// queue's concurrency.
		opts = append(opts, dbos.WithResumeQueue(queue))
	}
	_, err = dbos.ResumeWorkflow[json.RawMessage](c.c, id, opts...)
	return toAppErr(err, "resume workflow "+id)
}

// Fork starts a new workflow from the steps of id before startStep, which it
// runs again, on the queue id belongs on (rerunQueue), and returns the new
// workflow's id.
func (c *Client) Fork(ctx context.Context, id string, startStep uint) (string, error) {
	found, err := dbos.ListWorkflows(c.c, dbos.WithFilterWorkflowIDs(id),
		dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	if err != nil {
		return "", toAppErr(err, "find workflow "+id)
	}
	if len(found) == 0 {
		return "", apperr.New(codes.NotFound, "no workflow has the id "+id)
	}
	handle, err := dbos.ForkWorkflow[json.RawMessage](c.c, dbos.ForkWorkflowInput{
		OriginalWorkflowID: id,
		StartStep:          startStep,
		ApplicationVersion: ApplicationVersion,
		QueueName:          rerunQueue(found[0]),
		// DBOS gives a fork no timeout of its own. Without the original's, a
		// run retrying an Unavailable step would hold its queue without end.
		Timeout: found[0].Timeout,
	})
	if err != nil {
		return "", toAppErr(err, "fork workflow "+id)
	}
	return handle.GetWorkflowID(), nil
}

// rerunQueue returns the queue the run s is run again on: the one its record
// still names, else the one its workflow belongs on
// ([usecase.QueueOfWorkflow]), since DBOS clears the queue of a run it
// cancels; "" for none.
func rerunQueue(s dbos.WorkflowStatus) string {
	if s.QueueName != "" {
		return s.QueueName
	}
	return usecase.QueueOfWorkflow(s.Name)
}

// Delete deletes the record of the workflow id, after an admin handled it by
// hand.
func (c *Client) Delete(ctx context.Context, id string) error {
	return toAppErr(dbos.DeleteWorkflows(c.c, []string{id}), "delete workflow "+id)
}

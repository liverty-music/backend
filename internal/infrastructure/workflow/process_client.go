package workflow

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

var _ usecase.Workflows = (*ProcessClient)(nil)

// ProcessClient starts workflows and reads their results through the database
// functions of schema app: app.start_<workflow> and app.read_workflow_result.
// API servers and jobs use it. Their database roles reach no table of the
// workflow engine, and may execute only the functions of the workflows their
// work starts (OpenSpec change grant-each-process-only-what-it-uses, design
// decision 3).
type ProcessClient struct {
	db *rdb.Database
}

// NewProcessClient returns a client on the process's own database pool.
func NewProcessClient(db *rdb.Database) *ProcessClient {
	return &ProcessClient{db: db}
}

// workflowName is what a workflow that can be started from outside the worker
// is called, so that its name can be part of the name of its function.
var workflowName = regexp.MustCompile(`^[a-z]+(-[a-z]+)*$`)

// startArguments are the arguments of every app.start_<workflow> function.
const startArguments = "($1, $2, $3, $4, $5, $6, $7, $8)"

// Start enqueues the named workflow once per id.
//
// # Possible errors
//
//   - InvalidArgument: the options do not fit the queue, or give no deadline.
//   - Aborted: the id belongs to another workflow.
//   - Unavailable: the database cannot be reached.
//   - Internal: the process may not start this workflow.
func (c *ProcessClient) Start(ctx context.Context, workflow, id string, input any, opts ...usecase.StartOption) error {
	if !workflowName.MatchString(workflow) {
		return apperr.New(codes.InvalidArgument, "workflow "+workflow+" cannot be started from outside the worker")
	}
	req, err := newEnqueue(workflow, false, opts...)
	if err != nil {
		return err
	}
	in, err := json.Marshal(input)
	if err != nil {
		return apperr.Wrap(err, codes.Internal, "encode the input of workflow "+workflow)
	}
	var attributes *string
	if attrs := traceAttributes(ctx); attrs != nil {
		raw, err := json.Marshal(attrs)
		if err != nil {
			return apperr.Wrap(err, codes.Internal, "encode the trace of workflow "+workflow)
		}
		attributes = new(string(raw))
	}
	var partitionKey *string
	if req.partitionKey != "" {
		partitionKey = &req.partitionKey
	}
	query := "SELECT app.start_" + strings.ReplaceAll(workflow, "-", "_") + startArguments
	_, err = c.db.Pool.Exec(ctx, query,
		id, string(in), req.queue, max(req.timeout.Milliseconds(), 1), req.delay.Milliseconds(),
		int32(req.priority), partitionKey, attributes)
	if rdb.IsUniqueViolation(err) {
		return apperr.Wrap(err, codes.Aborted, "start workflow "+workflow+": the id belongs to another workflow")
	}
	return toAppErr(err, "start workflow "+workflow)
}

// storedResult is what app.read_workflow_result returns of a workflow.
type storedResult struct {
	status        string
	output        *string
	error         *string
	serialization *string
}

// ended reports whether the workflow has no more to do.
func (r storedResult) ended() bool {
	switch dbos.WorkflowStatusType(r.status) {
	case dbos.WorkflowStatusSuccess, dbos.WorkflowStatusError,
		dbos.WorkflowStatusCancelled, dbos.WorkflowStatusMaxRecoveryAttemptsExceeded:
		return true
	default:
		return false
	}
}

const readResultQuery = `SELECT status, output, error, serialization FROM app.read_workflow_result($1)`

// Await waits up to timeout for the workflow id to end and decodes its result
// into out. A workflow the process may not start does not exist for it.
//
// # Possible errors
//
//   - NotFound: no workflow the process may start has the id.
//   - DeadlineExceeded: the timeout passed while the workflow was running.
//   - Canceled: the caller gave up, or the workflow was cancelled.
//   - Unavailable: the database cannot be reached.
//
// A run that ended with an error returns it with its own code, marked
// [usecase.ErrWorkflowFailed].
func (c *ProcessClient) Await(ctx context.Context, id string, timeout time.Duration, out any) error {
	wait, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(awaitPollingInterval)
	defer ticker.Stop()
	for {
		var r storedResult
		err := c.db.Pool.QueryRow(wait, readResultQuery, id).Scan(&r.status, &r.output, &r.error, &r.serialization)
		switch {
		case err == nil && r.ended():
			return decodeResult(id, r, out)
		case wait.Err() != nil:
			return toAppErr(wait.Err(), "await workflow "+id)
		case errors.Is(err, usecase.ErrNoFreeConnection):
			// The server is busy, which says nothing about the run: its result
			// is not there yet, and the next poll reads again.
		case errors.Is(err, pgx.ErrNoRows):
			return apperr.New(codes.NotFound, "no workflow has the id "+id)
		case err != nil:
			return toAppErr(err, "await workflow "+id)
		}
		select {
		case <-wait.Done():
			return toAppErr(wait.Err(), "await workflow "+id)
		case <-ticker.C:
		}
	}
}

// DBOS's two formats of a stored value: the portable one of a run started
// through a database function, and the Go one of a run the worker started,
// which is base64 of JSON with a marker for nil.
const (
	portableSerialization = "portable_json"
	nilOutput             = "__DBOS_NIL"
)

// decodeResult decodes the outcome of the ended workflow id into out.
func decodeResult(id string, r storedResult, out any) error {
	portable := r.serialization != nil && *r.serialization == portableSerialization
	switch dbos.WorkflowStatusType(r.status) {
	case dbos.WorkflowStatusCancelled:
		return apperr.New(codes.Canceled, "workflow "+id+" was cancelled")
	case dbos.WorkflowStatusMaxRecoveryAttemptsExceeded:
		return apperr.New(codes.Internal, "workflow "+id+" was recovered too many times")
	}
	if r.error != nil && *r.error != "" {
		err := storedError(*r.error, portable)
		if _, ok := errors.AsType[*runFailure](err); ok {
			return fmt.Errorf("workflow %s: %w: %w", id, usecase.ErrWorkflowFailed, err)
		}
		return toAppErr(err, "await workflow "+id)
	}
	if dbos.WorkflowStatusType(r.status) == dbos.WorkflowStatusError {
		return apperr.New(codes.Internal, "workflow "+id+" ended in an error that was not stored")
	}
	if out == nil || r.output == nil || *r.output == "" || *r.output == nilOutput {
		return nil
	}
	raw := []byte(*r.output)
	if !portable {
		decoded, err := base64.StdEncoding.DecodeString(*r.output)
		if err != nil {
			return apperr.Wrap(err, codes.Internal, "decode the result of workflow "+id)
		}
		raw = decoded
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return apperr.Wrap(err, codes.Internal, "decode the result of workflow "+id)
	}
	return nil
}

// storedError reads the stored error of a run.
func storedError(stored string, portable bool) error {
	if portable {
		var pe dbos.PortableWorkflowError
		if err := json.Unmarshal([]byte(stored), &pe); err == nil && (pe.Name != "" || pe.Message != "") {
			return restored(&pe)
		}
		return errors.New(stored)
	}
	if decoded, err := dbos.NewGobSerializer().Decode(&stored); err == nil {
		if e, ok := decoded.(error); ok {
			return e
		}
	}
	return errors.New(stored)
}

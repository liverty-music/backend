package workflow

import (
	"context"
	"errors"
	"log/slog"
)

// retriedByCaller are the entries that DBOS writes at ERROR for a failure after
// which it, or [newContext], tries again. TestEngineLog_MessagesMatchModule
// fails when the module no longer writes one of them.
var retriedByCaller = map[string]struct{}{
	// A step that failed; the workflow goes on.
	"step failed, retrying": {},
	// A query that could not reach the system tables.
	"Retrying transient database error":    {},
	"Retrying database connection failure": {},
	"Retrying closed database connection":  {},
	"Retrying database network error":      {},
	"Error waiting for notification":       {},
	// A subscription to the notifications that lost its connection, whose
	// rollback therefore fails too. The listener subscribes again; when it gives
	// up, DBOS writes "Failed to acquire listener connection", which stays at
	// ERROR.
	"Failed to rollback transaction after LISTEN error": {},
	"Failed to rollback transaction after COMMIT error": {},
	// One attempt of newContext to connect. It tries again, and returns the
	// error of the last attempt, which the process logs as its failed start.
	"failed to create system database": {},
}

// engineLog is the handler of DBOS's log. An ERROR entry of the worker alerts
// an admin, so it writes at WARNING what DBOS logs at ERROR although nobody has
// anything to do: a failure that is tried again, and a call that was cancelled,
// which is how a stop ends the queries still running. A step whose last try
// fails ends its workflow, which [LogKeyWorkflowNeedsAdmin] reports.
type engineLog struct {
	slog.Handler
}

// Handle implements [slog.Handler].
func (h engineLog) Handle(ctx context.Context, r slog.Record) error {
	if r.Level > slog.LevelWarn && isNoFailure(r) {
		r.Level = slog.LevelWarn
		if !h.Enabled(ctx, r.Level) {
			return nil
		}
	}
	return h.Handler.Handle(ctx, r)
}

// WithAttrs implements [slog.Handler]; the new handler lowers the entries too.
func (h engineLog) WithAttrs(attrs []slog.Attr) slog.Handler {
	return engineLog{h.Handler.WithAttrs(attrs)}
}

// WithGroup implements [slog.Handler]; the new handler lowers the entries too.
func (h engineLog) WithGroup(name string) slog.Handler {
	return engineLog{h.Handler.WithGroup(name)}
}

// isNoFailure reports whether r is about a try that is made again or a
// cancelled call.
func isNoFailure(r slog.Record) bool {
	if _, ok := retriedByCaller[r.Message]; ok {
		return true
	}
	cancelled := false
	r.Attrs(func(a slog.Attr) bool {
		err, ok := a.Value.Any().(error)
		cancelled = ok && errors.Is(err, context.Canceled)
		return !cancelled
	})
	return cancelled
}

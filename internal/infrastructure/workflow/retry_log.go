package workflow

import (
	"context"
	"log/slog"
)

// msgStepRetry is what DBOS logs, at ERROR, each time a step failed and is tried
// again.
const msgStepRetry = "step failed, retrying"

// retryAtWarning is the handler of DBOS's log. It writes the entry of a step
// that is tried again at WARNING: the ERROR entries of the worker alert an
// admin, who has nothing to do while the workflow still goes on. A step whose
// last try fails ends its workflow, which [LogKeyWorkflowNeedsAdmin] reports.
type retryAtWarning struct {
	slog.Handler
}

// Handle implements [slog.Handler].
func (h retryAtWarning) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == msgStepRetry && r.Level > slog.LevelWarn {
		r.Level = slog.LevelWarn
		if !h.Enabled(ctx, r.Level) {
			return nil
		}
	}
	return h.Handler.Handle(ctx, r)
}

// WithAttrs implements [slog.Handler]; the new handler lowers the entry too.
func (h retryAtWarning) WithAttrs(attrs []slog.Attr) slog.Handler {
	return retryAtWarning{h.Handler.WithAttrs(attrs)}
}

// WithGroup implements [slog.Handler]; the new handler lowers the entry too.
func (h retryAtWarning) WithGroup(name string) slog.Handler {
	return retryAtWarning{h.Handler.WithGroup(name)}
}

package rdb

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"
)

// entryTimeoutQuery sets the statement timeout for the rest of the
// transaction, as SET LOCAL does; SET LOCAL itself takes no parameter.
const entryTimeoutQuery = `SELECT set_config('statement_timeout', $1, true)`

// boundEntryCreation sets, for the rest of tx, how long one statement of an
// entry creation may take, its wait for a lock included; past it the creation
// fails with Unavailable (see toAppErr). In an API server the lock wait limit of
// the connection ([WithLockWaitLimit]) is shorter and ends that wait first.
func boundEntryCreation(ctx context.Context, tx pgx.Tx, timeout, msg string, attrs []slog.Attr) error {
	if _, err := tx.Exec(ctx, entryTimeoutQuery, timeout); err != nil {
		return toAppErr(err, msg, attrs...)
	}
	return nil
}

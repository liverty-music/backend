package rdb

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"
)

// entryTimeoutsQuery sets both timeouts for the rest of the transaction, as
// SET LOCAL does; SET LOCAL itself takes no parameter.
const entryTimeoutsQuery = `SELECT set_config('lock_timeout', $1, true), set_config('statement_timeout', $1, true)`

// boundEntryCreation sets, for the rest of tx, the lock and statement timeouts
// of an entry creation, so a creation that waits on a lock fails with
// Unavailable (see toAppErr) instead of holding the connection.
func boundEntryCreation(ctx context.Context, tx pgx.Tx, timeout, msg string, attrs []slog.Attr) error {
	if _, err := tx.Exec(ctx, entryTimeoutsQuery, timeout); err != nil {
		return toAppErr(err, msg, attrs...)
	}
	return nil
}

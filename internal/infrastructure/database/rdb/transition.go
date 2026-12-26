package rdb

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
)

// stateNumber is the type of a state the database stores as a number.
type stateNumber interface {
	~int8 | ~int16
}

// applyTransition moves the row id of table to t.To with query, a
// compare-and-set the repository declares,
//
//	UPDATE table SET column = $2[, ...] WHERE id = $1 AND column = ANY($3)
//
// so a row a concurrent writer already moved out of t.From is not
// overwritten. Zero rows affected is the lost race and fails with
// FailedPrecondition; the caller rolls its transaction back. A transition that
// changes nothing is not applied.
//
// table names the row in errors. A query that sets further columns numbers
// their placeholders from $4, in the order of extraArgs ("lost_reason = $4").
func applyTransition[S stateNumber](ctx context.Context, tx pgx.Tx, query, table, id string, t entity.Transition[S], extraArgs ...any) error {
	if !t.Changed() {
		return nil
	}
	from := statesOf(t.From)
	tag, err := tx.Exec(ctx, query, append([]any{id, int16(t.To), from}, extraArgs...)...)
	if err != nil {
		return toAppErr(err, "failed to apply the state transition", slog.String("table", table), slog.String("id", id))
	}
	if tag.RowsAffected() == 0 {
		return apperr.New(codes.FailedPrecondition, "the row was changed concurrently",
			slog.String("table", table), slog.String("id", id), slog.Int("to", int(t.To)))
	}
	return nil
}

// statesOf returns the stored numbers of states, for an `= ANY($n)` guard.
func statesOf[S stateNumber](states []S) []int16 {
	numbers := make([]int16, len(states))
	for i, s := range states {
		numbers[i] = int16(s)
	}
	return numbers
}

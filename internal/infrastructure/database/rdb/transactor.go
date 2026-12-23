package rdb

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/usecase"
)

// Transactor implements [usecase.Transactor] for PostgreSQL.
type Transactor struct {
	db *Database
}

var _ usecase.Transactor = (*Transactor)(nil)

// recordLock is how one kind of record is locked.
type recordLock struct {
	name  string
	query string
}

// recordLocks are the locks of [Transactor.Run]. FOR UPDATE also stops an
// insert of a row that references the record until the run ends.
var recordLocks = map[usecase.LockedRecord]recordLock{
	usecase.LockedSeries:           {"series", `SELECT 1 FROM series WHERE id = $1 FOR UPDATE`},
	usecase.LockedUser:             {"user", `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`},
	usecase.LockedOrganizer:        {"organizer", `SELECT 1 FROM organizers WHERE id = $1 FOR UPDATE`},
	usecase.LockedArtist:           {"artist", `SELECT 1 FROM artists WHERE id = $1 FOR UPDATE`},
	usecase.LockedConcertCandidate: {"concert candidate", `SELECT 1 FROM concert_candidates WHERE id = $1 FOR UPDATE`},
}

// NewTransactor creates a Transactor over db.
func NewTransactor(db *Database) *Transactor {
	return &Transactor{db: db}
}

// Run implements [usecase.Transactor].
func (t *Transactor) Run(ctx context.Context, lock usecase.Lock, fn func(ctx context.Context) error) error {
	record, ok := recordLocks[lock.Record]
	if !ok || lock.ID == "" {
		return apperr.New(codes.InvalidArgument, "the lock names no record",
			slog.Int("record", int(lock.Record)), slog.String("id", lock.ID))
	}
	attrs := []slog.Attr{slog.String("locked_record", record.name), slog.String("id", lock.ID)}
	tx, err := t.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin the transaction", attrs...)
	}
	// Rollback releases the lock when fn fails, a cancelled ctx included; after
	// a commit it is a no-op.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if err := tx.QueryRow(ctx, record.query, lock.ID).Scan(new(int)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(codes.NotFound, "the "+record.name+" does not exist", attrs...)
		}
		return toAppErr(err, "failed to lock the "+record.name, attrs...)
	}
	if err := fn(WithStepTx(ctx, tx)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit the transaction", attrs...)
	}
	return nil
}

// Attempt implements [usecase.Transactor].
func (t *Transactor) Attempt(ctx context.Context, fn func(ctx context.Context) error) error {
	tx, err := t.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin the attempt")
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := fn(WithStepTx(ctx, tx)); err != nil {
		return err
	}
	return toAppErr(tx.Commit(ctx), "failed to commit the attempt")
}

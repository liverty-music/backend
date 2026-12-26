package rdb

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
)

// Transactor implements [usecase.Transactor] for PostgreSQL.
type Transactor struct {
	db *Database
}

var _ usecase.Transactor = (*Transactor)(nil)

// The locks of [Transactor]. FOR UPDATE also stops an insert of a row that
// references the record until the run ends.
const (
	lockSeriesQuery           = `SELECT 1 FROM series WHERE id = $1 FOR UPDATE`
	lockUserQuery             = `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`
	lockOrganizerQuery        = `SELECT 1 FROM organizers WHERE id = $1 FOR UPDATE`
	lockArtistQuery           = `SELECT 1 FROM artists WHERE id = $1 FOR UPDATE`
	lockConcertCandidateQuery = `SELECT 1 FROM concert_candidates WHERE id = $1 FOR UPDATE`
)

// NewTransactor creates a Transactor over db.
func NewTransactor(db *Database) *Transactor {
	return &Transactor{db: db}
}

// LockSeries implements [usecase.Transactor].
func (t *Transactor) LockSeries(ctx context.Context, id string, fn func(ctx context.Context) error) error {
	return t.locked(ctx, "series", lockSeriesQuery, id, fn)
}

// LockUser implements [usecase.Transactor].
func (t *Transactor) LockUser(ctx context.Context, id entity.UserID, fn func(ctx context.Context) error) error {
	return t.locked(ctx, "user", lockUserQuery, string(id), fn)
}

// LockOrganizer implements [usecase.Transactor].
func (t *Transactor) LockOrganizer(ctx context.Context, id string, fn func(ctx context.Context) error) error {
	return t.locked(ctx, "organizer", lockOrganizerQuery, id, fn)
}

// LockArtist implements [usecase.Transactor].
func (t *Transactor) LockArtist(ctx context.Context, id string, fn func(ctx context.Context) error) error {
	return t.locked(ctx, "artist", lockArtistQuery, id, fn)
}

// LockConcertCandidate implements [usecase.Transactor].
func (t *Transactor) LockConcertCandidate(ctx context.Context, id string, fn func(ctx context.Context) error) error {
	return t.locked(ctx, "concert candidate", lockConcertCandidateQuery, id, fn)
}

// locked runs fn in one transaction after query locked the record named name
// with id.
func (t *Transactor) locked(ctx context.Context, name, query, id string, fn func(ctx context.Context) error) error {
	if id == "" {
		return apperr.New(codes.InvalidArgument, "the lock names no record", slog.String("locked_record", name))
	}
	attrs := []slog.Attr{slog.String("locked_record", name), slog.String("id", id)}
	tx, err := t.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin the transaction", attrs...)
	}
	// Rollback releases the lock when fn fails, a cancelled ctx included; after
	// a commit it is a no-op.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if err := tx.QueryRow(ctx, query, id).Scan(new(int)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(codes.NotFound, "the "+name+" does not exist", attrs...)
		}
		return toAppErr(err, "failed to lock the "+name, attrs...)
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

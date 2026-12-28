package rdb

import (
	"context"
	"errors"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
)

// SimilarArtistRepository implements [entity.SimilarArtistRepository] over the
// tables artist_similar_mbids and listening_dump_state.
type SimilarArtistRepository struct {
	db *Database
}

var _ entity.SimilarArtistRepository = (*SimilarArtistRepository)(nil)

// NewSimilarArtistRepository creates the repository of the similar artists.
func NewSimilarArtistRepository(db *Database) *SimilarArtistRepository {
	return &SimilarArtistRepository{db: db}
}

const (
	// similarArtistLockQuery serialises replacements, so two runs of the
	// import cannot interleave, also before the first dump was ever applied.
	// Readers take no lock.
	similarArtistLockQuery = `SELECT pg_advisory_xact_lock(hashtextextended('listening_dump_state', 0))`

	getAppliedListeningDumpQuery = `SELECT dump_id, listener_count FROM listening_dump_state`

	// A delete, not TRUNCATE, which would block every reader until the commit.
	deleteSimilarArtistsQuery = `DELETE FROM artist_similar_mbids`

	upsertListeningDumpStateQuery = `
		INSERT INTO listening_dump_state (singleton, dump_id, listener_count)
		VALUES (true, $1, $2)
		ON CONFLICT (singleton) DO UPDATE
		SET dump_id = EXCLUDED.dump_id, listener_count = EXCLUDED.listener_count
	`
)

// GetAppliedListeningDump implements [entity.SimilarArtistRepository].
func (r *SimilarArtistRepository) GetAppliedListeningDump(ctx context.Context) (*entity.AppliedListeningDump, error) {
	return appliedListeningDumpOf(r.db.Pool.QueryRow(ctx, getAppliedListeningDumpQuery))
}

// appliedListeningDumpOf reads the row of the applied dump; nil when there is
// none.
func appliedListeningDumpOf(row pgx.Row) (*entity.AppliedListeningDump, error) {
	applied := &entity.AppliedListeningDump{}
	err := row.Scan(&applied.ID, &applied.ListenerCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, toAppErr(err, "failed to read the applied listening dump")
	}
	return applied, nil
}

// ReplaceSimilar implements [entity.SimilarArtistRepository]. The lists are
// deleted and copied in anew in one transaction: nearly every list changes with
// each dump, so comparing them first would save nothing, and MVCC shows a
// reader the lists from before until the commit.
func (r *SimilarArtistRepository) ReplaceSimilar(ctx context.Context, dumpID string, listenerCount int, similar []entity.SimilarArtists) error {
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin the replacement of the similar artists")
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, similarArtistLockQuery); err != nil {
		return toAppErr(err, "failed to lock the similar artists")
	}
	applied, err := appliedListeningDumpOf(tx.QueryRow(ctx, getAppliedListeningDumpQuery))
	if err != nil {
		return err
	}
	// Dump identifiers start with the date and time of the dump, so they sort
	// in the order of the dumps.
	if applied != nil && applied.ID > dumpID {
		return apperr.New(codes.FailedPrecondition, "a newer listening dump is applied",
			slog.String("applied_dump_id", applied.ID), slog.String("dump_id", dumpID))
	}

	if _, err := tx.Exec(ctx, deleteSimilarArtistsQuery); err != nil {
		return toAppErr(err, "failed to delete the similar artists")
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"artist_similar_mbids"}, []string{"mbid", "similar_mbids"},
		pgx.CopyFromSlice(len(similar), func(i int) ([]any, error) {
			return similarArtistsRow(similar[i])
		}),
	); err != nil {
		return toAppErr(err, "failed to copy in the similar artists")
	}
	if _, err := tx.Exec(ctx, upsertListeningDumpStateQuery, dumpID, listenerCount); err != nil {
		return toAppErr(err, "failed to record the applied listening dump")
	}
	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit the similar artists")
	}
	return nil
}

// similarArtistsRow returns the row of one list, its MBIDs as UUIDs.
func similarArtistsRow(s entity.SimilarArtists) ([]any, error) {
	mbid, err := uuid.Parse(s.MBID)
	if err != nil {
		return nil, apperr.Wrap(err, codes.Internal, "an MBID is not a UUID", slog.String("mbid", s.MBID))
	}
	similar := make([]uuid.UUID, len(s.SimilarMBIDs))
	for i, m := range s.SimilarMBIDs {
		if similar[i], err = uuid.Parse(m); err != nil {
			return nil, apperr.Wrap(err, codes.Internal, "an MBID is not a UUID", slog.String("mbid", m))
		}
	}
	return []any{mbid, similar}, nil
}

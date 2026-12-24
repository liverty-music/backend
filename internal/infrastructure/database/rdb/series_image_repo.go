package rdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
)

// SeriesImageRepository implements entity.SeriesImageRepository over the
// series_images and series_cover_images tables.
type SeriesImageRepository struct {
	db        *Database
	announcer Announcer
}

var _ entity.SeriesImageRepository = (*SeriesImageRepository)(nil)

// NewSeriesImageRepository creates a SeriesImageRepository.
func NewSeriesImageRepository(db *Database, announcer Announcer) *SeriesImageRepository {
	return &SeriesImageRepository{db: db, announcer: announcer}
}

// Create stores the series image for the Series it is attached to,
// idempotently: a series image already stored is left unchanged.
//
// # Announces
//
// SERIES_IMAGE.uploaded, the request to process the image, with the series
// image as payload and seriesID as ce_subject, in the transaction of the
// insert. Nothing when the series image was already stored.
func (r *SeriesImageRepository) Create(ctx context.Context, seriesImage *entity.SeriesImage, seriesID string) error {
	attrs := []slog.Attr{slog.String("series_image_id", seriesImage.ID), slog.String("series_id", seriesID)}
	attrsJSON, err := json.Marshal(seriesImage.Attributes)
	if err != nil {
		return apperr.New(codes.Internal, fmt.Sprintf("marshal image attributes: %v", err))
	}
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin series image insert", attrs...)
	}
	// Rollback is a no-op after a successful Commit.
	defer func() { _ = tx.Rollback(ctx) }()

	var id string
	err = tx.QueryRow(ctx, insertSeriesImageIdempotentQuery, seriesImage.ID, seriesImage.OrganizerID, attrsJSON).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return toAppErr(err, "failed to insert series image row", attrs...)
	}
	if err := announceAbout(ctx, r.announcer, tx, entity.SubjectSeriesImageUploaded, seriesID, seriesImage); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit series image insert", attrs...)
	}
	return nil
}

// Get retrieves a single series image row by id. Returns NotFound when no
// row exists.
func (r *SeriesImageRepository) Get(ctx context.Context, seriesImageID string) (*entity.SeriesImage, error) {
	var (
		m        entity.SeriesImage
		attrsRaw []byte
	)
	err := r.db.Pool.QueryRow(ctx, getSeriesImageQuery, seriesImageID).Scan(
		&m.ID, &m.OrganizerID, &attrsRaw,
	)
	if err != nil {
		return nil, toAppErr(err, "failed to find series image by id", slog.String("series_image_id", seriesImageID))
	}
	if len(attrsRaw) > 0 {
		if err := json.Unmarshal(attrsRaw, &m.Attributes); err != nil {
			return nil, apperr.New(codes.Internal, fmt.Sprintf("unmarshal image attributes: %v", err))
		}
	}
	return &m, nil
}

// ReplaceCover atomically re-points a series' cover to newSeriesImageID and
// returns the prior series image id (empty string when the series had no cover or
// when series_cover_images already points to newSeriesImageID — idempotent on re-delivery).
// The old series image row is deleted inside the same transaction so the DB stays
// consistent even when the caller crashes before reclaiming GCS objects.
//
// The Series is locked first, so of two images cut over at the same time the
// second sees the first's result, and the newer one stays.
func (r *SeriesImageRepository) ReplaceCover(ctx context.Context, seriesID, newSeriesImageID string) (string, error) {
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return "", toAppErr(err, "failed to begin cut-over transaction")
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := tx.QueryRow(ctx, recordLocks[usecase.LockedSeries].query, seriesID).Scan(new(int)); err != nil {
		return "", toAppErr(err, "failed to lock the series", slog.String("series_id", seriesID))
	}
	var oldSeriesImageID sql.NullString
	if err := tx.QueryRow(ctx, selectCoverImageIDQuery, seriesID).Scan(&oldSeriesImageID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", toAppErr(err, "failed to read current cover image", slog.String("series_id", seriesID))
	}

	// Idempotency: already pointing to the new id — nothing to do.
	if oldSeriesImageID.Valid && oldSeriesImageID.String == newSeriesImageID {
		if err := tx.Commit(ctx); err != nil {
			return "", toAppErr(err, "failed to commit no-op cut-over transaction")
		}
		return "", nil
	}

	// The ids are UUIDv7 in lower case, so their order is the order in which the
	// uploads were requested.
	if oldSeriesImageID.Valid && oldSeriesImageID.String > strings.ToLower(newSeriesImageID) {
		return "", apperr.New(codes.FailedPrecondition, "the series has a newer cover",
			slog.String("series_id", seriesID), slog.String("cover_series_image_id", oldSeriesImageID.String),
			slog.String("new_series_image_id", newSeriesImageID))
	}

	if err := switchCover(ctx, tx, seriesID, oldSeriesImageID.String, newSeriesImageID); err != nil {
		return "", err
	}

	if err := tx.Commit(ctx); err != nil {
		return "", toAppErr(err, "failed to commit cut-over transaction")
	}

	return oldSeriesImageID.String, nil
}

// switchCover makes newID the cover of the Series in tx and deletes the row of
// oldID, the cover until now; oldID is empty when the Series had none.
func switchCover(ctx context.Context, tx pgx.Tx, seriesID, oldID, newID string) error {
	// Upsert series_cover_images to point to the new series image id.
	if _, err := tx.Exec(ctx, deleteSeriesCoverImageBySeriesQuery, seriesID); err != nil {
		return toAppErr(err, "failed to delete old series_cover_images row", slog.String("series_id", seriesID))
	}
	if _, err := tx.Exec(ctx, insertSeriesCoverImageQuery, seriesID, newID); err != nil {
		if IsForeignKeyViolation(err) {
			return apperr.New(codes.NotFound, "series image not found")
		}
		return toAppErr(err, "failed to insert new series_cover_images row",
			slog.String("series_id", seriesID),
			slog.String("new_series_image_id", newID),
		)
	}

	// Delete the old series image row so the DB does not accumulate orphaned rows.
	if oldID != "" {
		if _, err := tx.Exec(ctx, deleteCoverImageRowQuery, oldID); err != nil {
			return toAppErr(err, "failed to delete old series image row",
				slog.String("series_id", seriesID),
				slog.String("old_series_image_id", oldID),
			)
		}
	}
	return nil
}

// Delete removes a series image row by id. Missing rows are silently skipped so
// the operation is idempotent.
func (r *SeriesImageRepository) Delete(ctx context.Context, seriesImageID string) error {
	if _, err := r.db.Pool.Exec(ctx, deleteSeriesImageQuery, seriesImageID); err != nil {
		return toAppErr(err, "failed to delete series image row", slog.String("series_image_id", seriesImageID))
	}
	return nil
}

// ListByOrganizer returns every series image row owned by the organizer, ordered by id
// (creation order, as ids are UUIDv7). Returns an empty slice when it owns none.
func (r *SeriesImageRepository) ListByOrganizer(ctx context.Context, organizerID string) ([]*entity.SeriesImage, error) {
	rows, err := r.db.Pool.Query(ctx, listSeriesImagesByOrganizerQuery, organizerID)
	if err != nil {
		return nil, toAppErr(err, "failed to list series images by organizer", slog.String("organizer_id", organizerID))
	}
	defer rows.Close()

	seriesImage := []*entity.SeriesImage{}
	for rows.Next() {
		var (
			m        entity.SeriesImage
			attrsRaw []byte
		)
		if err := rows.Scan(&m.ID, &m.OrganizerID, &attrsRaw); err != nil {
			return nil, toAppErr(err, "failed to scan series images", slog.String("organizer_id", organizerID))
		}
		if len(attrsRaw) > 0 {
			if err := json.Unmarshal(attrsRaw, &m.Attributes); err != nil {
				return nil, apperr.New(codes.Internal, fmt.Sprintf("unmarshal image attributes: %v", err))
			}
		}
		seriesImage = append(seriesImage, &m)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "failed to iterate series images", slog.String("organizer_id", organizerID))
	}
	return seriesImage, nil
}

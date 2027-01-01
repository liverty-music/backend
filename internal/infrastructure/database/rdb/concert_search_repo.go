package rdb

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/liverty-music/backend/internal/entity"
)

// ConcertSearchRepository implements entity.ConcertSearchRepository interface for PostgreSQL.
type ConcertSearchRepository struct {
	db *Database
}

const (
	getConcertSearchByArtistIDQuery = `
		SELECT artist_id, search_time, status, last_find_time
		FROM concert_searches
		WHERE artist_id = $1
	`
	listConcertSearchesByArtistsQuery = `
		SELECT artist_id, search_time, status, last_find_time
		FROM concert_searches
		WHERE artist_id = ANY($1::uuid[])
	`
	countConcertSearchesSinceQuery = `
		SELECT count(*) FROM concert_searches WHERE search_time >= $1
	`
	upsertConcertSearchQuery = `
		INSERT INTO concert_searches (artist_id, search_time, status)
		VALUES ($1, NOW(), $2)
		ON CONFLICT (artist_id) DO UPDATE SET search_time = NOW(), status = $2
		RETURNING search_time
	`
	updateConcertSearchStatusQuery = `
		UPDATE concert_searches
		SET status = $3
		WHERE artist_id = $1 AND search_time = $2
	`
	markConcertSearchFoundQuery = `
		UPDATE concert_searches
		SET last_find_time = NOW()
		WHERE artist_id = $1
	`
	deleteConcertSearchQuery = `
		DELETE FROM concert_searches
		WHERE artist_id = $1
	`
)

// NewConcertSearchRepository creates a new concert search repository instance.
func NewConcertSearchRepository(db *Database) *ConcertSearchRepository {
	return &ConcertSearchRepository{db: db}
}

// GetByArtistID retrieves the concert search for a specific artist.
func (r *ConcertSearchRepository) GetByArtistID(ctx context.Context, artistID string) (*entity.ConcertSearch, error) {
	var log entity.ConcertSearch
	// last_find_time is nullable; scan into a pointer so a NULL maps to the
	// zero value rather than a scan error.
	var lastFound *time.Time
	err := r.db.Pool.QueryRow(ctx, getConcertSearchByArtistIDQuery, artistID).
		Scan(&log.ArtistID, &log.SearchTime, &log.Status, &lastFound)
	if err != nil {
		return nil, toAppErr(err, "failed to get concert search", slog.String("artist_id", artistID))
	}
	if lastFound != nil {
		log.LastFindTime = *lastFound
	}
	return &log, nil
}

// ListByArtists implements [entity.ConcertSearchRepository].
func (r *ConcertSearchRepository) ListByArtists(ctx context.Context, artistIDs []string) ([]*entity.ConcertSearch, error) {
	if len(artistIDs) == 0 {
		return []*entity.ConcertSearch{}, nil
	}
	attrs := slog.Int("artist_count", len(artistIDs))
	rows, err := r.db.Pool.Query(ctx, listConcertSearchesByArtistsQuery, artistIDs)
	if err != nil {
		return nil, toAppErr(err, "failed to list concert searches", attrs)
	}
	searches, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*entity.ConcertSearch, error) {
		var s entity.ConcertSearch
		var lastFound *time.Time
		if err := row.Scan(&s.ArtistID, &s.SearchTime, &s.Status, &lastFound); err != nil {
			return nil, err
		}
		if lastFound != nil {
			s.LastFindTime = *lastFound
		}
		return &s, nil
	})
	if err != nil {
		return nil, toAppErr(err, "failed to read concert searches", attrs)
	}
	return searches, nil
}

// CountSince implements [entity.ConcertSearchRepository].
func (r *ConcertSearchRepository) CountSince(ctx context.Context, since time.Time) (int, error) {
	var count int
	if err := r.db.Pool.QueryRow(ctx, countConcertSearchesSinceQuery, since).Scan(&count); err != nil {
		return 0, toAppErr(err, "failed to count concert searches")
	}
	return count, nil
}

// Upsert creates or updates the concert search for an artist with the given status.
func (r *ConcertSearchRepository) Upsert(ctx context.Context, artistID string, status entity.ConcertSearchStatus) (time.Time, error) {
	var searchTime time.Time
	err := r.db.Pool.QueryRow(ctx, upsertConcertSearchQuery, artistID, string(status)).Scan(&searchTime)
	if err != nil {
		return time.Time{}, toAppErr(err, "failed to upsert concert search", slog.String("artist_id", artistID))
	}
	return searchTime, nil
}

// UpdateStatus sets the status of the artist's concert search whose search
// time is searchTime.
func (r *ConcertSearchRepository) UpdateStatus(ctx context.Context, artistID string, searchTime time.Time, status entity.ConcertSearchStatus) error {
	_, err := r.db.Pool.Exec(ctx, updateConcertSearchStatusQuery, artistID, searchTime, string(status))
	if err != nil {
		return toAppErr(err, "failed to update concert search status", slog.String("artist_id", artistID))
	}
	return nil
}

// MarkFound records that a search for the artist discovered at least one new
// concert by setting last_find_time to the current time. It assumes a row
// already exists (the pending Upsert creates it before the search runs).
func (r *ConcertSearchRepository) MarkFound(ctx context.Context, artistID string) error {
	_, err := r.db.Pool.Exec(ctx, markConcertSearchFoundQuery, artistID)
	if err != nil {
		return toAppErr(err, "failed to mark concert search found", slog.String("artist_id", artistID))
	}
	return nil
}

// Delete removes the concert search for a specific artist.
func (r *ConcertSearchRepository) Delete(ctx context.Context, artistID string) error {
	_, err := r.db.Pool.Exec(ctx, deleteConcertSearchQuery, artistID)
	if err != nil {
		return toAppErr(err, "failed to delete concert search", slog.String("artist_id", artistID))
	}
	return nil
}

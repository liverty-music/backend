package rdb

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/liverty-music/backend/internal/entity"
)

// listTopArtistsQuery lists the artists offered to fans (Verified, activity
// not ended) that perform in an upcoming fan-visible concert, one whose date
// at its venue is today or later: first those with an upcoming concert in the
// country $1, by their number of upcoming concerts there, then the rest, by
// their number of upcoming concerts anywhere; ties by id, so the order is
// stable. $1 NULL counts no concert as in the country. The artists not
// offered to fans are left out before LIMIT $2.
const listTopArtistsQuery = `
	SELECT a.id, a.name, a.mbid, a.fanart, a.fanart_sync_time, a.hero_fanart_image_id, a.official_site_check_time, a.activity_ended, a.listening_mbid, a.mbid_status, a.known_names, ` + artistOrganizerColumn + `
	FROM concert_artists ca
	JOIN events e ON e.id = ca.event_id
	JOIN series s ON s.id = e.series_id
	JOIN venues v ON v.id = e.venue_id
	JOIN artists a ON a.id = ca.artist_id
	WHERE a.mbid_status = 'verified' AND NOT a.activity_ended
	  AND e.local_event_date >= (now() AT TIME ZONE v.time_zone)::date` + fanVisibilityGuard + `
	GROUP BY a.id
	ORDER BY count(*) FILTER (WHERE v.country_code = $1::text) DESC, count(*) DESC, a.id
	LIMIT $2
`

// ListTop returns the artists offered to fans that have an upcoming concert,
// those with one in the named country first (see listTopArtistsQuery). A
// country name [entity.TopCountryCode] does not recognize orders every artist
// by its upcoming concerts anywhere. A limit of 0 means
// [entity.DefaultTopLimit].
func (r *ArtistRepository) ListTop(ctx context.Context, country string, limit int32) ([]*entity.Artist, error) {
	if limit <= 0 {
		limit = entity.DefaultTopLimit
	}
	var code *string
	if c, ok := entity.TopCountryCode(country); ok {
		code = &c
	}

	rows, err := r.db.Pool.Query(ctx, listTopArtistsQuery, code, limit)
	if err != nil {
		return nil, toAppErr(err, "failed to list top artists", slog.String("country", country))
	}
	artists, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*entity.Artist, error) {
		return scanArtist(row.Scan)
	})
	if err != nil {
		return nil, toAppErr(err, "failed to scan top artists", slog.String("country", country))
	}
	if artists == nil {
		artists = []*entity.Artist{}
	}
	return artists, nil
}

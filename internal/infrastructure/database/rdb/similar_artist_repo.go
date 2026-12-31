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

// SimilarArtistRepository implements [entity.SimilarArtistRepository] and
// [entity.SimilarArtistLister] over the tables artist_similar_mbids and
// listening_dump_state.
type SimilarArtistRepository struct {
	db *Database
}

var (
	_ entity.SimilarArtistRepository = (*SimilarArtistRepository)(nil)
	_ entity.SimilarArtistLister     = (*SimilarArtistRepository)(nil)
)

// NewSimilarArtistRepository creates the repository of the similar artists.
func NewSimilarArtistRepository(db *Database) *SimilarArtistRepository {
	return &SimilarArtistRepository{db: db}
}

const (
	// listSimilarArtistsQuery reads the artists similar to the artist with
	// MBID $1 and id $3, at most $2 of them (0: all), in the stored order. The
	// list is the one stored under $1 or, when there is none, under the MBID the
	// catalog merged $1 into or, when there is none either, under an MBID the
	// catalog merged into $1 (the longest, then the smallest MBID): the lists
	// keep the MBIDs of the listening dump, which can be older than the
	// catalog. COALESCE evaluates a lookup only when those before it found
	// nothing, so artist_redirects is scanned by mbid, which has no index, only
	// for an artist without a list of its own. A stored MBID the catalog merged
	// stands for the artist it was merged into, and one that stands for the
	// given artist is left out, also when another row is registered under it.
	//
	// A listed artist registered under that MBID or a stored one (matched) is
	// read from its own row, once, at its first position, and left out when its
	// activity has ended. The copy of the catalog is read only for the others:
	// most similar artists are registered, and the copy is far larger than the
	// database's memory. OFFSET 0 keeps PostgreSQL from folding the lateral
	// into a join, which would look up every listed artist; so kept, it is not
	// run for a registered one. An
	// unregistered one the catalog does not know or marks as ended is left out,
	// as is the given artist found under its listening MBID, all before the
	// limit. An unregistered row has an empty id and no listening MBID but its
	// MBID.
	listSimilarArtistsQuery = `
		WITH list AS (
			SELECT COALESCE(
				(SELECT similar_mbids FROM artist_similar_mbids WHERE mbid = ($1::text)::uuid),
				(SELECT s.similar_mbids
					FROM musicbrainz.artist_redirects r
					JOIN artist_similar_mbids s ON s.mbid = r.mbid::uuid
					WHERE r.merged_mbid = $1::text),
				(SELECT s.similar_mbids
					FROM musicbrainz.artist_redirects r
					JOIN artist_similar_mbids s ON s.mbid = r.merged_mbid::uuid
					WHERE r.mbid = $1::text
					ORDER BY cardinality(s.similar_mbids) DESC, s.mbid
					LIMIT 1)
			) AS similar_mbids
		), seed AS (
			SELECT COALESCE((SELECT mbid FROM musicbrainz.artist_redirects WHERE merged_mbid = $1::text), $1::text) AS mbid
		), listed AS (
			SELECT COALESCE(r.mbid, u.mbid::text) AS mbid, array_agg(u.mbid::text) AS stored, min(u.position) AS position
			FROM list
			CROSS JOIN unnest(list.similar_mbids) WITH ORDINALITY AS u(mbid, position)
			LEFT JOIN musicbrainz.artist_redirects r ON r.merged_mbid = u.mbid::text
			WHERE COALESCE(r.mbid, u.mbid::text) <> (SELECT mbid FROM seed)
			GROUP BY 1
		), matched AS (
			SELECT x.id AS artist_id, min(l.mbid) AS mbid, min(l.position) AS position
			FROM listed l
			LEFT JOIN LATERAL (
				SELECT id FROM artists
				WHERE mbid = ANY(l.stored || l.mbid) OR listening_mbid = ANY(l.stored || l.mbid)
				ORDER BY (mbid = l.mbid) DESC, id
				LIMIT 1
			) x ON true
			GROUP BY x.id, CASE WHEN x.id IS NULL THEN l.mbid END
		)
		SELECT COALESCE(a.id::text, ''), COALESCE(a.name, c.name), COALESCE(a.mbid, c.mbid), a.fanart, a.fanart_sync_time, a.hero_fanart_image_id, a.official_site_check_time, COALESCE(a.activity_ended, false), CASE WHEN a.id IS NULL THEN c.mbid ELSE a.listening_mbid END, COALESCE(a.mbid_status, 'unverified'), a.known_names, ` + artistOrganizerColumn + `
		FROM matched m
		LEFT JOIN artists a ON a.id = m.artist_id
		LEFT JOIN LATERAL (
			SELECT mbid, name FROM musicbrainz.artists
			WHERE m.artist_id IS NULL AND mbid = m.mbid AND NOT activity_ended
			OFFSET 0
		) c ON true
		WHERE CASE WHEN a.id IS NULL
			THEN c.mbid IS NOT NULL
			ELSE NOT a.activity_ended AND a.id IS DISTINCT FROM NULLIF($3::text, '')::uuid
		END
		ORDER BY m.position
		LIMIT NULLIF($2::int, 0)`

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

// ListSimilar implements [entity.SimilarArtistLister]. It reads the stored
// list, the registered artists and the copy of the catalog in one snapshot.
func (r *SimilarArtistRepository) ListSimilar(ctx context.Context, artist *entity.Artist, limit int32) ([]*entity.Artist, error) {
	artists := []*entity.Artist{}
	err := readCatalogCopy(ctx, r.db, func(tx pgx.Tx) error {
		applied, err := appliedListeningDumpOf(tx.QueryRow(ctx, getAppliedListeningDumpQuery))
		if err != nil {
			return err
		}
		if applied == nil {
			return apperr.New(codes.Unavailable, "no listening dump has been applied yet")
		}
		rows, err := tx.Query(ctx, listSimilarArtistsQuery, artist.MBID, max(limit, 0), artist.ID)
		if err != nil {
			return toAppErr(err, "failed to list the similar artists")
		}
		defer rows.Close()
		for rows.Next() {
			similar, err := scanArtist(rows.Scan)
			if err != nil {
				return toAppErr(err, "failed to scan a similar artist")
			}
			artists = append(artists, similar)
		}
		if err := rows.Err(); err != nil {
			return toAppErr(err, "failed to list the similar artists")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return artists, nil
}

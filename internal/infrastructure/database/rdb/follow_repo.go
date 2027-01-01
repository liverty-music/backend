package rdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// FollowRepository implements entity.FollowRepository interface for PostgreSQL.
type FollowRepository struct {
	db        *Database
	announcer Announcer
}

const (
	// followInsertQuery passes the hype column explicitly so the Go domain
	// constant entity.DefaultHype is the source-of-truth on the write path
	// rather than the DB column DEFAULT. The DB DEFAULT remains as a safety
	// net for any future code path that omits the column.
	followInsertQuery = `
		INSERT INTO followed_artists (user_id, artist_id, hype, hype_set_by, create_time)
		VALUES ($1, $2, $3, 'default', now())
	`
	// followUserLockQuery locks the fan's users row, the lock every write of
	// the fan's Follows and FollowPlan takes ([Transactor.LockUser]),
	// so the limit checks below and the insert see no concurrent change.
	followUserLockQuery = `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`
	// followTierQuery reads the fan's tier under that lock; no row is
	// live_house.
	followTierQuery  = `SELECT tier FROM follow_plans WHERE user_id = $1`
	followCountQuery = `SELECT count(*) FROM followed_artists WHERE user_id = $1`
	// followCreationsTodayQuery counts the fan's new follows since 00:00 JST
	// today.
	followCreationsTodayQuery = `
		SELECT count(*) FROM follow_creations
		WHERE user_id = $1
		  AND create_time >= (date_trunc('day', now() AT TIME ZONE 'Asia/Tokyo') AT TIME ZONE 'Asia/Tokyo')
	`
	followCreationInsertQuery = `INSERT INTO follow_creations (user_id, create_time) VALUES ($1, now())`
	// followCreationPruneQuery deletes the fan's records older than 2 days,
	// which no daily count reads any more.
	followCreationPruneQuery = `
		DELETE FROM follow_creations
		WHERE user_id = $1 AND create_time < now() - interval '2 days'
	`
	// followDeleteQuery removes the follow and returns its hype level, so the
	// removal is announced with the Follow as it was; no row when the user
	// does not follow the artist.
	followDeleteQuery = `
		DELETE FROM followed_artists
		WHERE user_id = $1 AND artist_id = $2
		RETURNING hype, hype_set_by
	`
	// followSetHypeQuery sets the hype level as set by the fan, only when the
	// level or who set it differs, so a level the fan set again changes no
	// row.
	followSetHypeQuery = `
		UPDATE followed_artists
		SET hype = $3, hype_set_by = 'fan'
		WHERE user_id = $1 AND artist_id = $2 AND (hype <> $3 OR hype_set_by <> 'fan')
	`
	// followLockQuery reads the Follow under its row lock, which a concurrent
	// followSetHypeQuery waits for (or holds first).
	followLockQuery = `
		SELECT hype, hype_set_by FROM followed_artists
		WHERE user_id = $1 AND artist_id = $2
		FOR UPDATE
	`
	followRaiseHypeQuery = `
		UPDATE followed_artists
		SET hype = $3, hype_set_by = 'inference'
		WHERE user_id = $1 AND artist_id = $2
	`
	followExistsQuery = `
		SELECT EXISTS (SELECT 1 FROM followed_artists WHERE user_id = $1 AND artist_id = $2)
	`
	followListByUserQuery = `
		SELECT a.id, a.name, COALESCE(a.mbid, ''), a.fanart, a.hero_fanart_image_id, a.mbid_status, fa.hype, fa.hype_set_by, fa.create_time
		FROM artists a
		JOIN followed_artists fa ON a.id = fa.artist_id
		WHERE fa.user_id = $1
	`
	followListAllQuery = `
		SELECT a.id, a.name, COALESCE(a.mbid, ''), a.activity_ended, MIN(fa.create_time)
		FROM artists a
		JOIN followed_artists fa ON a.id = fa.artist_id
		GROUP BY a.id
	`
	followListFollowersQuery = `
		SELECT fa.user_id, fa.hype, ` + homeColumns + `, COALESCE(u.preferred_language, '')
		FROM followed_artists fa
		JOIN users u ON u.id = fa.user_id
		` + homeJoin + `
		WHERE fa.artist_id = $1
	`
)

// NewFollowRepository creates a new follow repository instance that records
// its announcements through announcer.
func NewFollowRepository(db *Database, announcer Announcer) *FollowRepository {
	return &FollowRepository{db: db, announcer: announcer}
}

// Follow establishes a follow relationship between a user and an artist at
// entity.DefaultHype, set by default, with the current time as its create
// time. Under the lock on the fan's users row it refuses, in this order, a
// repeat follow (AlreadyExists, before any count), a follow at or beyond the
// follow limit of the fan's tier read under the lock (FailedPrecondition), and
// a follow after entity.MaxNewFollowsPerDay new follows since 00:00 JST today
// (ResourceExhausted). A stored follow also records a follow_creations row,
// which outlives an unfollow, and prunes the fan's rows older than 2 days. An
// unknown user or artist is NotFound.
//
// # Announces
//
// FOLLOW.created with the new Follow, in the transaction of the insert.
// Nothing on any failure.
func (r *FollowRepository) Follow(ctx context.Context, userID, artistID string) error {
	attrs := []slog.Attr{slog.String("user_id", userID), slog.String("artist_id", artistID)}
	return r.inTx(ctx, "follow artist", attrs, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, followUserLockQuery, userID).Scan(new(int)); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return apperr.New(codes.NotFound, "the user does not exist", attrs...)
			}
			return toAppErr(err, "failed to lock the user", attrs...)
		}
		if err := checkNewFollow(ctx, tx, userID, artistID, attrs); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, followInsertQuery, userID, artistID, string(entity.DefaultHype)); err != nil {
			if IsForeignKeyViolation(err) {
				return apperr.New(codes.NotFound, "the artist does not exist", attrs...)
			}
			return toAppErr(err, "failed to follow artist", attrs...)
		}
		if _, err := tx.Exec(ctx, followCreationInsertQuery, userID); err != nil {
			return toAppErr(err, "failed to record the new follow", attrs...)
		}
		if _, err := tx.Exec(ctx, followCreationPruneQuery, userID); err != nil {
			return toAppErr(err, "failed to prune old new-follow records", attrs...)
		}
		follow := &entity.Follow{UserID: userID, ArtistID: artistID, Hype: entity.DefaultHype, HypeSetBy: entity.HypeSetByDefault}
		return announce(ctx, r.announcer, tx, entity.SubjectFollowCreated, follow)
	})
}

// checkNewFollow refuses, under the lock on the fan's users row, a repeat
// follow (AlreadyExists), a follow at or beyond the follow limit of the fan's
// tier (FailedPrecondition) and a follow after entity.MaxNewFollowsPerDay new
// follows since 00:00 JST today (ResourceExhausted), in that order.
func checkNewFollow(ctx context.Context, tx pgx.Tx, userID, artistID string, attrs []slog.Attr) error {
	var exists bool
	if err := tx.QueryRow(ctx, followExistsQuery, userID, artistID).Scan(&exists); err != nil {
		return toAppErr(err, "failed to read the follow", attrs...)
	}
	if exists {
		return apperr.New(codes.AlreadyExists, "already following")
	}
	tier := entity.FollowPlanTierLiveHouse
	var stored string
	switch err := tx.QueryRow(ctx, followTierQuery, userID).Scan(&stored); {
	case err == nil:
		tier = entity.FollowPlanTier(stored)
	case !errors.Is(err, pgx.ErrNoRows):
		return toAppErr(err, "failed to read the follow plan", attrs...)
	}
	var count int
	if err := tx.QueryRow(ctx, followCountQuery, userID).Scan(&count); err != nil {
		return toAppErr(err, "failed to count the follows", attrs...)
	}
	if !tier.MayFollowOneMore(count) {
		return apperr.New(codes.FailedPrecondition, "the follow limit of the plan is reached",
			append(attrs, slog.String("tier", string(tier)), slog.Int("follow_count", count))...)
	}
	var today int
	if err := tx.QueryRow(ctx, followCreationsTodayQuery, userID).Scan(&today); err != nil {
		return toAppErr(err, "failed to count today's new follows", attrs...)
	}
	if today >= entity.MaxNewFollowsPerDay {
		return apperr.New(codes.ResourceExhausted, "the daily limit of new follows is reached", attrs...)
	}
	return nil
}

// Unfollow removes a follow relationship. Removing one that does not exist
// succeeds.
//
// # Announces
//
// FOLLOW.removed with the Follow as it was, in the transaction of the
// removal. Nothing when the user did not follow the artist.
func (r *FollowRepository) Unfollow(ctx context.Context, userID, artistID string) error {
	attrs := []slog.Attr{slog.String("user_id", userID), slog.String("artist_id", artistID)}
	return r.inTx(ctx, "unfollow artist", attrs, func(tx pgx.Tx) error {
		var hype, setBy string
		err := tx.QueryRow(ctx, followDeleteQuery, userID, artistID).Scan(&hype, &setBy)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return toAppErr(err, "failed to unfollow artist", attrs...)
		}
		follow := &entity.Follow{UserID: userID, ArtistID: artistID, Hype: entity.Hype(hype), HypeSetBy: entity.HypeSetBy(setBy)}
		return announce(ctx, r.announcer, tx, entity.SubjectFollowRemoved, follow)
	})
}

// SetHype sets the enthusiasm tier for a followed artist, set by the fan.
// Setting the level the fan already set changes nothing; the same level set by
// default or by inference becomes set by the fan. A user who does not follow
// the artist fails with NotFound.
//
// # Announces
//
// FOLLOW.hype_changed with the Follow at its new level, set by the fan, in the
// transaction of the change. Nothing when nothing changed or on failure.
func (r *FollowRepository) SetHype(ctx context.Context, userID, artistID string, hype entity.Hype) error {
	attrs := []slog.Attr{slog.String("user_id", userID), slog.String("artist_id", artistID), slog.String("hype", string(hype))}
	return r.inTx(ctx, "set hype", attrs, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, followSetHypeQuery, userID, artistID, string(hype))
		if err != nil {
			return toAppErr(err, "failed to set hype", attrs...)
		}
		if tag.RowsAffected() == 0 {
			var exists bool
			if err := tx.QueryRow(ctx, followExistsQuery, userID, artistID).Scan(&exists); err != nil {
				return toAppErr(err, "failed to read the follow", attrs...)
			}
			if !exists {
				return apperr.New(codes.NotFound, "follow relationship not found", attrs...)
			}
			return nil
		}
		follow := &entity.Follow{UserID: userID, ArtistID: artistID, Hype: hype, HypeSetBy: entity.HypeSetByFan}
		return announce(ctx, r.announcer, tx, entity.SubjectFollowHypeChanged, follow)
	})
}

// RaiseHype raises the Follow to hype, set by inference, when
// [entity.Follow.RaisableTo] allows it. It reads the Follow under its row
// lock, so a concurrent SetHype either commits first (and RaiseHype sees the
// fan's level) or waits and overwrites the raised level.
//
// # Announces
//
// FOLLOW.hype_changed with the Follow at its new level, set by inference, in
// the transaction of the change. Nothing when it changed nothing or on
// failure.
func (r *FollowRepository) RaiseHype(ctx context.Context, userID, artistID string, hype entity.Hype) (bool, error) {
	attrs := []slog.Attr{slog.String("user_id", userID), slog.String("artist_id", artistID), slog.String("hype", string(hype))}
	raised := false
	err := r.inTx(ctx, "raise hype", attrs, func(tx pgx.Tx) error {
		var current, setBy string
		err := tx.QueryRow(ctx, followLockQuery, userID, artistID).Scan(&current, &setBy)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(codes.NotFound, "follow relationship not found", attrs...)
		}
		if err != nil {
			return toAppErr(err, "failed to read the follow", attrs...)
		}
		follow := &entity.Follow{UserID: userID, ArtistID: artistID, Hype: entity.Hype(current), HypeSetBy: entity.HypeSetBy(setBy)}
		if !follow.RaisableTo(hype) {
			return nil
		}
		if _, err := tx.Exec(ctx, followRaiseHypeQuery, userID, artistID, string(hype)); err != nil {
			return toAppErr(err, "failed to raise hype", attrs...)
		}
		follow.Hype, follow.HypeSetBy = hype, entity.HypeSetByInference
		if err := announce(ctx, r.announcer, tx, entity.SubjectFollowHypeChanged, follow); err != nil {
			return err
		}
		raised = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return raised, nil
}

// inTx runs fn in one transaction, committed when fn succeeds. When ctx is
// bound to a caller's transaction ([Transactor.LockUser]), fn runs
// in it and the caller commits.
func (r *FollowRepository) inTx(ctx context.Context, op string, attrs []slog.Attr, fn func(pgx.Tx) error) error {
	if tx, ok := boundTx(ctx); ok {
		return fn(tx)
	}
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin "+op+" transaction", attrs...)
	}
	// Rollback is a no-op after a successful Commit.
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit "+op+" transaction", attrs...)
	}
	return nil
}

// ListByUser retrieves the list of artists followed by a user, including the
// hype level, who set it and when the user followed the artist.
func (r *FollowRepository) ListByUser(ctx context.Context, userID string) ([]*entity.FollowedArtist, error) {
	rows, err := r.db.Pool.Query(ctx, followListByUserQuery, userID)
	if err != nil {
		return nil, toAppErr(err, "failed to list followed artists", slog.String("user_id", userID))
	}
	defer rows.Close()

	var followed []*entity.FollowedArtist
	for rows.Next() {
		var a entity.Artist
		var fanartJSON []byte
		var heroID sql.NullString
		var hype, setBy string
		var createTime time.Time
		if err := rows.Scan(&a.ID, &a.Name, &a.MBID, &fanartJSON, &heroID, &a.MBIDStatus, &hype, &setBy, &createTime); err != nil {
			return nil, toAppErr(err, "failed to scan followed artist")
		}
		if heroID.Valid {
			a.HeroFanartImageID = &heroID.String
		}
		if len(fanartJSON) > 0 {
			var f entity.Fanart
			if err := json.Unmarshal(fanartJSON, &f); err != nil {
				return nil, toAppErr(err, "failed to unmarshal fanart JSON")
			}
			a.Fanart = &f
		}
		followed = append(followed, &entity.FollowedArtist{
			UserID:     userID,
			Artist:     &a,
			Hype:       entity.Hype(hype),
			HypeSetBy:  entity.HypeSetBy(setBy),
			CreateTime: createTime,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "error iterating followed artist rows")
	}
	return followed, nil
}

// ListAll retrieves all distinct artists followed by any user.
func (r *FollowRepository) ListAll(ctx context.Context) ([]*entity.AnyFollowedArtist, error) {
	rows, err := r.db.Pool.Query(ctx, followListAllQuery)
	if err != nil {
		return nil, toAppErr(err, "failed to list all followed artists")
	}
	defer rows.Close()

	var artists []*entity.AnyFollowedArtist
	for rows.Next() {
		a := entity.AnyFollowedArtist{Artist: &entity.Artist{}}
		if err := rows.Scan(&a.Artist.ID, &a.Artist.Name, &a.Artist.MBID, &a.Artist.ActivityEnded, &a.OldestFollowCreateTime); err != nil {
			return nil, toAppErr(err, "failed to scan followed artist")
		}
		artists = append(artists, &a)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "error iterating all followed artist rows")
	}
	return artists, nil
}

// ListFollowers retrieves all followers of an artist with their hype level and home area.
// User entities are partially populated with ID, Home (the home Area with its
// country and reference point, needed by Hype.MatchingConcerts to evaluate
// ProximityNearby), and
// PreferredLanguage for notification filtering and copy localization.
func (r *FollowRepository) ListFollowers(ctx context.Context, artistID string) ([]*entity.Follower, error) {
	rows, err := r.db.Pool.Query(ctx, followListFollowersQuery, artistID)
	if err != nil {
		return nil, toAppErr(err, "failed to list followers", slog.String("artist_id", artistID))
	}
	defer rows.Close()

	var followers []*entity.Follower
	for rows.Next() {
		var userID, hype, prefLang string
		var homeArea, homeCountry sql.NullString
		var refLat, refLng sql.NullFloat64
		if err := rows.Scan(&userID, &hype, &homeArea, &homeCountry, &refLat, &refLng, &prefLang); err != nil {
			return nil, toAppErr(err, "failed to scan follower row")
		}
		user := &entity.User{ID: userID, PreferredLanguage: prefLang}
		if homeArea.Valid {
			user.Home = &entity.Home{CountryCode: homeCountry.String, Level1: homeArea.String}
			if refLat.Valid && refLng.Valid {
				user.Home.ReferencePoint = &entity.Coordinates{
					Latitude:  refLat.Float64,
					Longitude: refLng.Float64,
				}
			}
		}
		followers = append(followers, &entity.Follower{
			ArtistID: artistID,
			User:     user,
			Hype:     entity.Hype(hype),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "error iterating follower rows")
	}
	return followers, nil
}

package rdb

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
)

// FollowPlanRepository implements entity.FollowPlanRepository for PostgreSQL.
type FollowPlanRepository struct {
	db *Database
}

var _ entity.FollowPlanRepository = (*FollowPlanRepository)(nil)

const (
	followPlanColumns = `user_id, tier, status, next_tier, period_end_time, provider_customer_id, provider_subscription_id, kept_artist_ids::text[]`

	followPlanGetQuery = `SELECT ` + followPlanColumns + ` FROM follow_plans WHERE user_id = $1`

	// followPlanUpsertQuery stores the provider-reported attributes and
	// leaves kept_artist_ids of an existing row unchanged.
	followPlanUpsertQuery = `
		INSERT INTO follow_plans (user_id, tier, status, next_tier, period_end_time, provider_customer_id, provider_subscription_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (user_id) DO UPDATE SET
			tier = EXCLUDED.tier,
			status = EXCLUDED.status,
			next_tier = EXCLUDED.next_tier,
			period_end_time = EXCLUDED.period_end_time,
			provider_customer_id = EXCLUDED.provider_customer_id,
			provider_subscription_id = EXCLUDED.provider_subscription_id
	`
	followPlanSetKeptArtistsQuery = `UPDATE follow_plans SET kept_artist_ids = $2::uuid[] WHERE user_id = $1`

	// followPlanUserLockQuery is the lock on the fan's users row that
	// FollowRepository.Follow also takes.
	followPlanUserLockQuery = `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`
)

// NewFollowPlanRepository creates a FollowPlan store.
func NewFollowPlanRepository(db *Database) *FollowPlanRepository {
	return &FollowPlanRepository{db: db}
}

// GetByUserID implements entity.FollowPlanRepository.
func (r *FollowPlanRepository) GetByUserID(ctx context.Context, userID string) (*entity.FollowPlan, error) {
	attrs := slog.String("user_id", userID)
	var (
		plan                                 entity.FollowPlan
		tier, status                         string
		nextTier, customerID, subscriptionID sql.NullString
		periodEnd                            sql.NullTime
		kept                                 []string
	)
	err := r.db.Pool.QueryRow(ctx, followPlanGetQuery, userID).Scan(
		&plan.UserID, &tier, &status, &nextTier, &periodEnd, &customerID, &subscriptionID, &kept)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(codes.NotFound, "the user has no follow plan", attrs)
	}
	if err != nil {
		return nil, toAppErr(err, "failed to get the follow plan", attrs)
	}
	plan.Tier = entity.FollowPlanTier(tier)
	plan.Status = entity.FollowPlanStatus(status)
	if nextTier.Valid {
		t := entity.FollowPlanTier(nextTier.String)
		plan.NextTier = &t
	}
	if periodEnd.Valid {
		t := periodEnd.Time
		plan.PeriodEndTime = &t
	}
	if customerID.Valid {
		plan.ProviderCustomerID = &customerID.String
	}
	if subscriptionID.Valid {
		plan.ProviderSubscriptionID = &subscriptionID.String
	}
	if kept == nil {
		kept = []string{}
	}
	plan.KeptArtistIDs = kept
	return &plan, nil
}

// Upsert implements entity.FollowPlanRepository.
func (r *FollowPlanRepository) Upsert(ctx context.Context, plan *entity.FollowPlan) error {
	attrs := []slog.Attr{slog.String("user_id", plan.UserID), slog.String("tier", string(plan.Tier))}
	return r.inTx(ctx, "upsert follow plan", attrs, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, followPlanUserLockQuery, plan.UserID).Scan(new(int)); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return apperr.New(codes.FailedPrecondition, "the user does not exist", attrs...)
			}
			return toAppErr(err, "failed to lock the user", attrs...)
		}
		var nextTier *string
		if plan.NextTier != nil {
			t := string(*plan.NextTier)
			nextTier = &t
		}
		var periodEnd *time.Time
		if plan.PeriodEndTime != nil {
			t := plan.PeriodEndTime.UTC()
			periodEnd = &t
		}
		if _, err := tx.Exec(ctx, followPlanUpsertQuery, plan.UserID, string(plan.Tier), string(plan.Status),
			nextTier, periodEnd, plan.ProviderCustomerID, plan.ProviderSubscriptionID); err != nil {
			return toAppErr(err, "failed to store the follow plan", attrs...)
		}
		return nil
	})
}

// SetKeptArtists implements entity.FollowPlanRepository.
func (r *FollowPlanRepository) SetKeptArtists(ctx context.Context, userID string, artistIDs []string) error {
	attrs := []slog.Attr{slog.String("user_id", userID), slog.Int("artist_count", len(artistIDs))}
	if len(artistIDs) > entity.MaxKeptArtists {
		return apperr.New(codes.InvalidArgument, "too many kept artists", attrs...)
	}
	if artistIDs == nil {
		artistIDs = []string{}
	}
	return r.inTx(ctx, "set kept artists", attrs, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, followPlanSetKeptArtistsQuery, userID, artistIDs)
		if err != nil {
			return toAppErr(err, "failed to set the kept artists", attrs...)
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(codes.NotFound, "the user has no follow plan", attrs...)
		}
		return nil
	})
}

// Serialize implements entity.FollowPlanRepository: it locks the fan's users
// row and runs fn on a context bound to the transaction, committed when fn
// succeeds.
func (r *FollowPlanRepository) Serialize(ctx context.Context, userID string, fn func(ctx context.Context) error) error {
	attrs := slog.String("user_id", userID)
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin the follow plan transaction", attrs)
	}
	// Rollback releases the lock when fn fails; after a commit it is a no-op.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if err := tx.QueryRow(ctx, followPlanUserLockQuery, userID).Scan(new(int)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(codes.NotFound, "the user does not exist", attrs)
		}
		return toAppErr(err, "failed to lock the user", attrs)
	}
	if err := fn(withBoundTx(ctx, tx)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit the follow plan transaction", attrs)
	}
	return nil
}

// inTx runs fn in one transaction, or in the caller's when ctx is bound to
// one (Serialize).
func (r *FollowPlanRepository) inTx(ctx context.Context, op string, attrs []slog.Attr, fn func(pgx.Tx) error) error {
	if tx, ok := boundTx(ctx); ok {
		return fn(tx)
	}
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin "+op+" transaction", attrs...)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit "+op+" transaction", attrs...)
	}
	return nil
}

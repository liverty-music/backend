package rdb

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
)

// EmailVerificationRepository implements entity.EmailVerificationRepository.
type EmailVerificationRepository struct {
	db        *Database
	announcer Announcer
}

var _ entity.EmailVerificationRepository = (*EmailVerificationRepository)(nil)

const (
	emailVerificationColumns = `id, user_id, email, attempts, create_time`

	deleteEmailVerificationOfUserQuery = `DELETE FROM email_verifications WHERE user_id = $1`

	insertEmailVerificationQuery = `
		INSERT INTO email_verifications (id, user_id, email, attempts, create_time)
		VALUES ($1, $2, $3, 0, NOW())
		RETURNING ` + emailVerificationColumns

	getEmailVerificationQuery = `SELECT ` + emailVerificationColumns + ` FROM email_verifications WHERE id = $1`

	getEmailVerificationByUserIDQuery = `SELECT ` + emailVerificationColumns + ` FROM email_verifications WHERE user_id = $1`

	// countEmailVerificationAttemptQuery counts in one statement, so attempts
	// made at once queue on the row and no more than the limit are counted.
	countEmailVerificationAttemptQuery = `
		UPDATE email_verifications SET attempts = attempts + 1
		WHERE user_id = $1 AND attempts < $2
		RETURNING ` + emailVerificationColumns

	hasEmailVerificationQuery = `SELECT EXISTS (SELECT 1 FROM email_verifications WHERE user_id = $1)`

	deleteEmailVerificationQuery = `
		DELETE FROM email_verifications WHERE id = $1 AND user_id = $2
		RETURNING email`

	confirmUserEmailQuery = `UPDATE users SET email = $2, email_verified = true WHERE id = $1`
)

// NewEmailVerificationRepository creates an EmailVerificationRepository whose
// confirmed changes are announced with announcer.
func NewEmailVerificationRepository(db *Database, announcer Announcer) *EmailVerificationRepository {
	return &EmailVerificationRepository{db: db, announcer: announcer}
}

func scanEmailVerification(row pgx.Row) (*entity.EmailVerification, error) {
	v := &entity.EmailVerification{}
	if err := row.Scan(&v.ID, &v.UserID, &v.Email, &v.Attempts, &v.CreateTime); err != nil {
		return nil, err
	}
	return v, nil
}

// Create implements [entity.EmailVerificationRepository].
func (r *EmailVerificationRepository) Create(ctx context.Context, userID, email string) (*entity.EmailVerification, error) {
	attrs := []slog.Attr{slog.String("user_id", userID)}
	if email == "" {
		return nil, apperr.New(codes.InvalidArgument, "email cannot be empty", attrs...)
	}
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return nil, toAppErr(err, "failed to begin the email verification", attrs...)
	}
	// Rollback is a no-op after a successful Commit.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if _, err := tx.Exec(ctx, deleteEmailVerificationOfUserQuery, userID); err != nil {
		return nil, toAppErr(err, "failed to remove the earlier email verification", attrs...)
	}
	v, err := scanEmailVerification(tx.QueryRow(ctx, insertEmailVerificationQuery, entity.NewID(), userID, email))
	if IsForeignKeyViolation(err) {
		return nil, apperr.Wrap(err, codes.NotFound, "user not found", attrs...)
	}
	if err != nil {
		return nil, toAppErr(err, "failed to create the email verification", attrs...)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, toAppErr(err, "failed to commit the email verification", attrs...)
	}
	return v, nil
}

// Get implements [entity.EmailVerificationRepository].
func (r *EmailVerificationRepository) Get(ctx context.Context, id string) (*entity.EmailVerification, error) {
	v, err := scanEmailVerification(r.db.Pool.QueryRow(ctx, getEmailVerificationQuery, id))
	if err != nil {
		return nil, toAppErr(err, "failed to get the email verification", slog.String("email_verification_id", id))
	}
	return v, nil
}

// GetByUserID implements [entity.EmailVerificationRepository].
func (r *EmailVerificationRepository) GetByUserID(ctx context.Context, userID string) (*entity.EmailVerification, error) {
	v, err := scanEmailVerification(r.db.Pool.QueryRow(ctx, getEmailVerificationByUserIDQuery, userID))
	if err != nil {
		return nil, toAppErr(err, "failed to get the user's email verification", slog.String("user_id", userID))
	}
	return v, nil
}

// CountAttempt implements [entity.EmailVerificationRepository].
func (r *EmailVerificationRepository) CountAttempt(ctx context.Context, userID string) (*entity.EmailVerification, error) {
	attrs := []slog.Attr{slog.String("user_id", userID)}
	v, err := scanEmailVerification(r.db.Pool.QueryRow(ctx, countEmailVerificationAttemptQuery, userID, entity.MaxEmailVerificationAttempts))
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		if err := r.db.Pool.QueryRow(ctx, hasEmailVerificationQuery, userID).Scan(&exists); err != nil {
			return nil, toAppErr(err, "failed to read the user's email verification", attrs...)
		}
		if exists {
			return nil, apperr.New(codes.ResourceExhausted, "no attempt is left for the email verification", attrs...)
		}
		return nil, apperr.New(codes.NotFound, "the user has no email verification", attrs...)
	}
	if err != nil {
		return nil, toAppErr(err, "failed to count the attempt", attrs...)
	}
	return v, nil
}

// Confirm implements [entity.EmailVerificationRepository]. It locks the User
// before the EmailVerification, as Create's callers do, so the two cannot wait
// for each other.
//
// # Announces
//
// USER.email_changed with the User as it was before the change, without its
// full name, phone number and display name, when the confirmed address differs
// from its email, letter case ignored; in the transaction of the change.
// Nothing when the User confirms their own email.
func (r *EmailVerificationRepository) Confirm(ctx context.Context, id string) (*entity.User, error) {
	attrs := []slog.Attr{slog.String("email_verification_id", id)}
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return nil, toAppErr(err, "failed to begin the confirmation", attrs...)
	}
	// Rollback is a no-op after a successful Commit.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	v, err := scanEmailVerification(tx.QueryRow(ctx, getEmailVerificationQuery, id))
	if err != nil {
		return nil, toAppErr(err, "failed to get the email verification", attrs...)
	}
	attrs = append(attrs, slog.String("user_id", v.UserID))
	if _, err := tx.Exec(ctx, lockUserRowQuery, v.UserID); err != nil {
		return nil, toAppErr(err, "failed to lock the user", attrs...)
	}
	before, err := scanUser(tx.QueryRow(ctx, getUserQuery, v.UserID))
	if err != nil {
		return nil, toAppErr(err, "failed to read the user", attrs...)
	}
	// Read again under the User's lock: a new EmailVerification may have
	// replaced it meanwhile.
	var email string
	if err := tx.QueryRow(ctx, deleteEmailVerificationQuery, id, v.UserID).Scan(&email); err != nil {
		return nil, toAppErr(err, "failed to remove the email verification", attrs...)
	}
	if _, err := tx.Exec(ctx, confirmUserEmailQuery, v.UserID, email); err != nil {
		if IsUniqueViolation(err) {
			return nil, apperr.Wrap(err, codes.AlreadyExists, "another user has the address", attrs...)
		}
		return nil, toAppErr(err, "failed to confirm the email", attrs...)
	}
	v.Email = email
	if v.IsChangeFrom(before.Email) {
		if err := announce(ctx, r.announcer, tx, entity.SubjectUserEmailChanged, before); err != nil {
			return nil, err
		}
	}
	after, err := scanUser(tx.QueryRow(ctx, getUserQuery, v.UserID))
	if err != nil {
		return nil, toAppErr(err, "failed to read the user", attrs...)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, toAppErr(err, "failed to commit the confirmation", attrs...)
	}
	return after, nil
}

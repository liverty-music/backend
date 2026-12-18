package rdb

import (
	"context"
	"log/slog"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
)

// EmailRepository implements entity.EmailRepository for PostgreSQL.
type EmailRepository struct {
	db *Database
}

// Compile-time interface compliance check.
var _ entity.EmailRepository = (*EmailRepository)(nil)

const createEmailQuery = `
	INSERT INTO emails (id, kind)
	VALUES ($1, $2)
	RETURNING create_time
`

// NewEmailRepository creates a new email repository instance.
func NewEmailRepository(db *Database) *EmailRepository {
	return &EmailRepository{db: db}
}

// Create implements [entity.EmailRepository].
func (r *EmailRepository) Create(ctx context.Context, kind entity.EmailKind) (*entity.Email, error) {
	if !kind.Valid() {
		return nil, apperr.New(codes.InvalidArgument, "the email kind is empty or unknown", slog.String("kind", string(kind)))
	}
	e := &entity.Email{ID: entity.NewID(), Kind: kind}
	if err := r.db.Pool.QueryRow(ctx, createEmailQuery, e.ID, string(e.Kind)).Scan(&e.CreateTime); err != nil {
		return nil, toAppErr(err, "failed to create email", slog.String("kind", string(kind)))
	}
	return e, nil
}

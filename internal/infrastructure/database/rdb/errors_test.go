package rdb_test

import (
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
)

func TestToAppErr_TransactionRollbackIsUnavailable(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"40P01", "40001"} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			err := rdb.ToAppErr(&pgconn.PgError{Code: code}, "failed")
			assert.ErrorIs(t, err, apperr.ErrUnavailable)
			assert.NotErrorIs(t, err, apperr.ErrAborted)
		})
	}
}

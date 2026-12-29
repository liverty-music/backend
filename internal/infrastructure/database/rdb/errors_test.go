package rdb_test

import (
	"context"
	"fmt"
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

func TestToAppErr_ContextEnd(t *testing.T) {
	t.Parallel()
	// The error pgx returns for a query whose context ended.
	ended := func(cause error) error { return fmt.Errorf("timeout: %w", cause) }

	t.Run("give a call whose time ended the code DeadlineExceeded", func(t *testing.T) {
		t.Parallel()

		err := rdb.ToAppErr(ended(context.DeadlineExceeded), "failed")

		assert.ErrorIs(t, err, apperr.ErrDeadlineExceeded)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("leave a cancelled call to the interceptor", func(t *testing.T) {
		t.Parallel()

		err := rdb.ToAppErr(ended(context.Canceled), "failed")

		assert.ErrorIs(t, err, context.Canceled)
		var appErr *apperr.AppErr
		assert.NotErrorAs(t, err, &appErr)
	})
}

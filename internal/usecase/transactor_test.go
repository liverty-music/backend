package usecase_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/mock"

	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

// runsAnyLock returns a Transactor that runs fn at once, whatever it locks.
// That the lock holds, and that a failed attempt is undone, is tested against
// the database.
func runsAnyLock(t *testing.T) *ucmocks.MockTransactor {
	t.Helper()
	m := ucmocks.NewMockTransactor(t)
	m.EXPECT().Run(mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(ctx context.Context, _ usecase.Lock, fn func(context.Context) error) error {
			return fn(ctx)
		}).Maybe()
	m.EXPECT().Attempt(mock.Anything, mock.Anything).
		RunAndReturn(func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }).Maybe()
	return m
}

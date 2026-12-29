package rdb_test

import (
	"context"
	"fmt"
	"net"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/testutil/dbproxy"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// @spec components/entity/user/delete "Store unreachable"
func TestUserRepository_Delete_StoreUnreachable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clone := testutil.NewDatabase(t)
	direct := openTestDB(t, clone, 2)
	user, err := rdb.NewUserRepository(direct, testAnnouncer).Create(ctx, newTestUser("ext-unreachable", "unreachable@example.com", "Unreachable"))
	require.NoError(t, err)

	proxy := dbproxy.Start(t, clone.Port)
	through := clone
	through.Port = proxy.Port()
	repo := rdb.NewUserRepository(openTestDB(t, through, 2), testAnnouncer)
	_, err = repo.Get(ctx, user.ID)
	require.NoError(t, err, "the store is reached through the proxy before it stops")

	proxy.Stop()

	// The first calls use the connections the stop broke; later ones fail to
	// connect.
	for range 4 {
		assert.ErrorIs(t, repo.Delete(ctx, user.ID), apperr.ErrUnavailable)
		assert.ErrorIs(t, repo.SerializeDeletion(ctx, user.ID, func(context.Context) error { return nil }), apperr.ErrUnavailable)
		_, err = repo.Get(ctx, user.ID)
		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	}
	_, err = rdb.NewUserRepository(direct, testAnnouncer).Get(ctx, user.ID)
	assert.NoError(t, err, "nothing was removed")
}

// @spec components/entity/user/forget-removed-identity "Store unreachable"
func TestUserRepository_ForgetRemovedIdentity_StoreUnreachable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clone := testutil.NewDatabase(t)
	direct := openTestDB(t, clone, 2)
	user, err := rdb.NewUserRepository(direct, testAnnouncer).Create(ctx, newTestUser("ext-forget-unreachable", "forget-unreachable@example.com", "Unreachable"))
	require.NoError(t, err)
	require.NoError(t, rdb.NewUserRepository(direct, testAnnouncer).Delete(ctx, user.ID))

	proxy := dbproxy.Start(t, clone.Port)
	through := clone
	through.Port = proxy.Port()
	repo := rdb.NewUserRepository(openTestDB(t, through, 2), testAnnouncer)
	_, err = repo.Get(ctx, "019e3029-8044-75fc-a662-2ddfce51178e")
	require.ErrorIs(t, err, apperr.ErrNotFound, "the store is reached through the proxy before it stops")

	proxy.Stop()

	for range 4 {
		assert.ErrorIs(t, repo.ForgetRemovedIdentity(ctx, "ext-forget-unreachable"), apperr.ErrUnavailable)
	}
	_, err = rdb.NewUserRepository(direct, testAnnouncer).Create(ctx, newTestUser("ext-forget-unreachable", "forget-unreachable-2@example.com", "Again"))
	assert.ErrorIs(t, err, apperr.ErrFailedPrecondition, "the record remains")
}

// A database that accepts the connection and never answers: the connection
// attempt times out while the caller's context goes on.
//
// @spec components/entity/user/delete "Store unreachable"
func TestUserRepository_Delete_StoreNotAnswering(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	cfg, err := pgxpool.ParseConfig(fmt.Sprintf("postgres://test-user@%s/db?sslmode=disable&connect_timeout=1", listener.Addr()))
	require.NoError(t, err)
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	repo := rdb.NewUserRepository(&rdb.Database{Pool: rdb.NewTracedPool(pool, "db", "127.0.0.1")}, testAnnouncer)

	err = repo.Delete(context.Background(), "019e3029-8044-75fc-a662-2ddfce51178e")

	assert.ErrorIs(t, err, apperr.ErrUnavailable)
}

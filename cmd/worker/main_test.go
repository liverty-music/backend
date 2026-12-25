// The tests are in package main because a main package cannot be imported.
package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/internal/infrastructure/server"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setupScratchDatabase gives the worker a database of its own, a copy of the
// migrated template, with empty DBOS system tables, and returns its name.
func setupScratchDatabase(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	db := testutil.NewDatabase(t)
	dsn := db.URL("app")

	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `DROP SCHEMA IF EXISTS dbos CASCADE`)
	require.NoError(t, err)
	require.NoError(t, conn.Close(ctx))

	// DBOS creates its tables with the SQL TestDBOSMigrationsMatchModule keeps
	// equal to the Atlas migration, so the copy's own dbos schema is replaced
	// by the one DBOS builds.
	require.NoError(t, dbos.Migrate(ctx, dsn, dbos.WithMigrateSchema(workflow.Schema)))
	return db.Name
}

// startDatabaseProxy listens on a local port and refuses every connection
// until open is set; then it forwards connections to the test database.
func startDatabaseProxy(t *testing.T, open *atomic.Bool) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			if !open.Load() {
				_ = client.Close()
				continue
			}
			upstream, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(testutil.DatabasePort()))
			if err != nil {
				_ = client.Close()
				continue
			}
			go func() { _, _ = io.Copy(upstream, client); _ = upstream.Close() }()
			go func() { _, _ = io.Copy(client, upstream); _ = client.Close() }()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

// probe returns the status code of the health server's path.
func probe(health *server.HealthServer, path string) int {
	rec := httptest.NewRecorder()
	health.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code
}

// The 3 minutes are scaled down to 8 seconds; the worker keeps trying for 5.
//
// The worker serves its goroutine leak profile while it waits, and leaks nothing
// once its queues and schedules run.
//
// @spec components/infrastructure/backend/process/goroutine-leak-detection "Profile of a healthy process"
// @spec components/infrastructure/backend/process/durable-workflows "Database unreachable at start"
func TestRun_DatabaseUnreachableAtStart(t *testing.T) {
	scratchDatabase := setupScratchDatabase(t)
	var open atomic.Bool
	port := startDatabaseProxy(t, &open)
	// The worker reads its configuration from the environment, as in its Pod.
	t.Setenv("ENVIRONMENT", "local")
	t.Setenv("DATABASE_HOST", "127.0.0.1")
	t.Setenv("DATABASE_PORT", strconv.Itoa(port))
	t.Setenv("DATABASE_NAME", scratchDatabase)
	t.Setenv("DATABASE_USER", "test-user")
	t.Setenv("LOGGING_LEVEL", "error")
	debugPort := testutil.SetDebugPort(t)

	logger, err := logging.New(logging.WithWriter(io.Discard))
	require.NoError(t, err)
	health := server.NewHealthServer("127.0.0.1:0")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, logger, health, di.InitializeWorkerApp) }()

	unreachableUntil := time.Now().Add(8 * time.Second)
	for time.Now().Before(unreachableUntil) {
		assert.Equal(t, http.StatusServiceUnavailable, probe(health, "/readyz"), "not ready while the database is unreachable")
		assert.Equal(t, http.StatusOK, probe(health, "/healthz"), "alive, so the Pod is never restarted")
		select {
		case err := <-done:
			t.Fatalf("the worker gave up while the database was unreachable: %v", err)
		case <-time.After(500 * time.Millisecond):
		}
	}

	testutil.RequireNoGoroutineLeak(t, debugPort)

	open.Store(true)
	require.Eventually(t, func() bool { return probe(health, "/readyz") == http.StatusOK }, 90*time.Second, 200*time.Millisecond,
		"ready once it runs its queues and schedules")
	assert.Equal(t, http.StatusOK, probe(health, "/healthz"))
	testutil.RequireNoGoroutineLeak(t, debugPort)

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(60 * time.Second):
		t.Fatal("the worker did not stop")
	}
}

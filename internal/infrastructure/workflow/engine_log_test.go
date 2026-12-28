package workflow_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The entries are matched by their message, so a new version of DBOS that words
// one differently would alert an admin on every retry again.
func TestEngineLog_MessagesMatchModule(t *testing.T) {
	t.Parallel()
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/dbos-inc/dbos-transact-golang").Output()
	require.NoError(t, err)

	var source strings.Builder
	require.NoError(t, filepath.WalkDir(strings.TrimSpace(string(dir)), func(path string, d fs.DirEntry, err error) error {
		if err != nil || filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
			return err
		}
		content, err := os.ReadFile(path)
		source.Write(content)
		return err
	}))

	for msg := range workflow.RetriedByCaller {
		assert.Contains(t, source.String(), fmt.Sprintf("ogger.Error(%q", msg))
	}
}

func TestEngineLog(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		msg  string
		err  error
		want string
	}{
		{"a step tried again", "step failed, retrying", errors.New("busy"), "WARN"},
		{"a query tried again", "Retrying closed database connection", errors.New("conn closed"), "WARN"},
		{"a cancelled call", "Error dequeuing workflows from queue", fmt.Errorf("begin: %w", context.Canceled), "WARN"},
		{"a failed call", "Error dequeuing workflows from queue", errors.New("permission denied"), "ERROR"},
		{"an entry without an error", "Workflow not found in registry", nil, "ERROR"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			logger := slog.New(workflow.NewEngineLog(slog.NewTextHandler(&buf, nil))).With("queue_name", "q")

			logger.Error(tt.msg, "partition_key", "", "error", tt.err)

			assert.Contains(t, buf.String(), "level="+tt.want+" ")
		})
	}
}

// The stop comes while the worker reads its queues, which a lock on their table
// holds up here.
//
// @spec components/infrastructure/backend/process/structured-logging "Normal shutdown"
func TestRuntime_StoppedWhileItReadsItsQueues(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	ctx := context.Background()
	rt, logs := startWorkerWithLogs(t, dsn, func(*workflow.Runtime) {})

	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `LOCK TABLE dbos.workflow_status IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)
	// Each queue is read at least once a second.
	time.Sleep(2 * time.Second)

	closed := make(chan error, 1)
	go func() { closed <- rt.Close() }()
	require.Eventually(t, func() bool {
		return strings.Contains(logs.String(), `"msg":"Error dequeuing workflows from queue"`)
	}, waitLimit, 10*time.Millisecond, "the stop interrupts a read")
	require.NoError(t, tx.Rollback(ctx))
	require.NoError(t, <-closed)

	assert.NotContains(t, logs.String(), `"level":"ERROR"`)
}

// The database drops the connection on which DBOS subscribes to its
// notifications in the middle of that transaction, so its rollback fails too.
func TestRuntime_DatabaseDropsTheListenerWhileItSubscribes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		statement string
		entry     string
	}{
		{"at LISTEN", "LISTEN", "Failed to rollback transaction after LISTEN error"},
		{"at COMMIT", "commit", "Failed to rollback transaction after COMMIT error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dsn := setupSystemDB(t)
			cfg, err := pgxpool.ParseConfig(dsn)
			require.NoError(t, err)
			drop := &listenerDrop{dsn: dsn, statement: tt.statement, subscribed: make(chan struct{})}
			cfg.ConnConfig.Tracer = drop
			pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
			require.NoError(t, err)
			t.Cleanup(pool.Close)
			logger, logs := newLogger(t)
			rt, err := workflow.NewRuntime(context.Background(), pool, logger)
			require.NoError(t, err)
			require.NoError(t, rt.Launch())
			t.Cleanup(func() { _ = rt.Close() })

			select {
			case <-drop.subscribed:
			case <-time.After(waitLimit):
				require.Fail(t, "the listener did not subscribe again", logs.String())
			}

			require.NoError(t, drop.err)
			assert.Contains(t, logs.String(), `"level":"WARN","msg":"`+tt.entry+`"`)
			assert.NotContains(t, logs.String(), `"level":"ERROR"`)
		})
	}
}

// listenerDrop is a tracer that ends the session of the first connection to
// subscribe to notifications just before that connection sends statement, and
// closes subscribed once a later one has subscribed.
type listenerDrop struct {
	dsn       string
	statement string

	mu         sync.Mutex
	listening  *pgx.Conn // the connection whose subscription is under way
	dropped    bool
	err        error
	subscribed chan struct{}
}

type tracedStatement struct{}

// TraceQueryStart implements [pgx.QueryTracer].
func (d *listenerDrop) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	d.mu.Lock()
	defer d.mu.Unlock()
	if strings.HasPrefix(data.SQL, "LISTEN") {
		d.listening = conn
	}
	if conn == d.listening && !d.dropped && strings.HasPrefix(data.SQL, d.statement) {
		d.dropped = true
		d.err = d.terminate(ctx, conn.PgConn().PID())
	}
	return context.WithValue(ctx, tracedStatement{}, data.SQL)
}

// TraceQueryEnd implements [pgx.QueryTracer].
func (d *listenerDrop) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if conn != d.listening || ctx.Value(tracedStatement{}) != "commit" {
		return
	}
	d.listening = nil
	if d.dropped && data.Err == nil {
		close(d.subscribed)
	}
}

// terminate ends the session pid and waits until it is gone.
func (d *listenerDrop) terminate(ctx context.Context, pid uint32) error {
	conn, err := pgx.Connect(ctx, d.dsn)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	var gone bool
	if err := conn.QueryRow(ctx, `SELECT pg_terminate_backend($1, 10000)`, pid).Scan(&gone); err != nil {
		return err
	}
	if !gone {
		return errors.New("the session did not end")
	}
	return nil
}

// The database drops every connection of a running worker, as when it restarts.
func TestRuntime_DatabaseDropsItsConnections(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	ctx := context.Background()
	_, logs := startWorkerWithLogs(t, dsn, func(rt *workflow.Runtime) {
		workflow.Register(rt, "echo", func(_ context.Context, _ usecase.Flow, in string) (string, error) { return in, nil })
	})
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()

	testutil.Eventually(t, func() bool {
		_, err := conn.Exec(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid()`)
		require.NoError(t, err)
		return strings.Contains(logs.String(), `"msg":"Retrying `)
	}, waitLimit, time.Millisecond, "a query meets a dropped connection")

	client := newClient(t, dsn)
	require.NoError(t, client.Start(ctx, "echo", "after", "works", usecase.WithTimeout(time.Hour)))
	var got string
	require.NoError(t, client.Await(ctx, "after", waitLimit, &got))
	assert.Equal(t, "works", got)
	assert.Contains(t, logs.String(), `"level":"WARN","msg":"Retrying `)
	assert.NotContains(t, logs.String(), `"level":"ERROR"`)
}

package migrationtest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/testutil"
)

const (
	// requiredSince is the last migration before the rules of checkMigration.
	// A file already applied cannot change.
	requiredSince = "20261229203825"

	// lockLimit is the first statement of a migration that runs in a
	// transaction. While such a migration waits for a table, every call that
	// needs the table queues behind it. The limit ends with the transaction. As
	// a parameter of the connection it would also cut the concurrent index
	// builds, and a file that lifts it neither gets it lifted again when Atlas
	// goes on after a failed statement, nor keeps that from the next file
	// (OpenSpec change limit-database-waits, design D6).
	lockLimit = `SET LOCAL lock_timeout = '5s';`
)

// skippingBuild is a concurrent index build that a second try skips. A build
// that is cut leaves an index the database cannot use. With IF NOT EXISTS the
// next try finds the name taken, goes on to drop the old index and reports
// success; without it, the next try fails there and names the index.
var skippingBuild = regexp.MustCompile(`(?i)\bINDEX\s+CONCURRENTLY\s+IF\s+NOT\s+EXISTS\b`)

// checkMigration returns what is wrong with the migration, or an empty string.
func checkMigration(sql string) string {
	var untransacted bool
	var statements []string
	for line := range strings.Lines(sql) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "-- atlas:txmode") && strings.HasSuffix(line, "none") {
			untransacted = true
		}
		if line != "" && !strings.HasPrefix(line, "--") {
			statements = append(statements, line)
		}
	}
	switch {
	case untransacted && skippingBuild.MatchString(strings.Join(statements, "\n")):
		return "it has to build an index CONCURRENTLY without IF NOT EXISTS"
	case !untransacted && (len(statements) == 0 || statements[0] != lockLimit):
		return "its first statement has to be: " + lockLimit
	}
	return ""
}

func TestMigrations_LockLimitAndIndexBuilds(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{"migrations", "reference-data"} {
		files, err := filepath.Glob(filepath.Join("../../../../../k8s/atlas/base", dir, "*.sql"))
		require.NoError(t, err)
		require.NotEmpty(t, files)
		for _, file := range files {
			if version, _, _ := strings.Cut(filepath.Base(file), "_"); version <= requiredSince {
				continue
			}
			sql, err := os.ReadFile(file)
			require.NoError(t, err)
			if wrong := checkMigration(string(sql)); wrong != "" {
				assert.Fail(t, "a migration breaks a rule of the db-migration-workflow skill", "%s: %s", file, wrong)
			}
		}
	}

	const alter = "ALTER TABLE t ADD COLUMN a int;"
	for name, tt := range map[string]struct {
		sql   string
		wrong string
	}{
		"a transaction with the limit":    {sql: "-- Why.\n" + lockLimit + "\n\n" + alter + "\n"},
		"a transaction without the limit": {sql: "-- Why.\n" + alter, wrong: "first statement"},
		"the limit after a change":        {sql: alter + "\n" + lockLimit, wrong: "first statement"},
		"a build that fails when cut":     {sql: "-- atlas:txmode none\n\n-- No IF NOT EXISTS.\nCREATE INDEX CONCURRENTLY i ON t (id);\n"},
		"a build that is skipped":         {sql: "-- atlas:txmode none\n\nCREATE UNIQUE INDEX CONCURRENTLY\n  IF NOT EXISTS i ON t (id);\n", wrong: "without IF NOT EXISTS"},
	} {
		if tt.wrong == "" {
			assert.Empty(t, checkMigration(tt.sql), name)
		} else {
			assert.Contains(t, checkMigration(tt.sql), tt.wrong, name)
		}
	}
}

// failureLimit ends a test whose migration waits for ever. It is long, because
// the server is busy with other tests.
const failureLimit = 5 * time.Minute

func connect(t *testing.T, ctx context.Context, database testutil.TestDatabase) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, database.URL("app"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// heldTable is a database whose table t has an index t_old and a change that is
// still open in holder, and a migration of that table.
type heldTable struct {
	conn   *pgx.Conn
	holder pgx.Tx
	url    string
	dir    string
}

func newHeldTable(t *testing.T, ctx context.Context, migration string) *heldTable {
	t.Helper()
	require.Empty(t, checkMigration(migration))
	database := testutil.NewEmptyDatabase(t)
	h := &heldTable{conn: connect(t, ctx, database), url: database.URL("app"), dir: t.TempDir()}
	_, err := h.conn.Exec(ctx, `CREATE SCHEMA app; CREATE TABLE app.t (id int); CREATE INDEX t_old ON app.t (id)`)
	require.NoError(t, err)
	h.holder, err = connect(t, ctx, database).Begin(ctx)
	require.NoError(t, err)
	_, err = h.holder.Exec(ctx, `INSERT INTO t VALUES (1)`)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(filepath.Join(h.dir, "20270101000000_change_t.sql"), []byte(migration), 0o600))
	out, err := exec.CommandContext(ctx, "atlas", "migrate", "hash", "--dir", "file://"+h.dir).CombinedOutput()
	require.NoError(t, err, "%s", out)
	return h
}

// apply runs the migration as the operator does. It grants nothing, so it does
// not hold the lock of [testutil.LockMigrations].
func (h *heldTable) apply(ctx context.Context) error {
	out, err := exec.CommandContext(ctx, "atlas", "migrate", "apply", "--allow-dirty", "--url", h.url, "--dir", "file://"+h.dir).CombinedOutput()
	if err != nil {
		return fmt.Errorf("atlas migrate apply: %w: %s", err, out)
	}
	return nil
}

// start runs apply and returns when the migration waits for the open change.
func (h *heldTable) start(t *testing.T, ctx context.Context) <-chan error {
	t.Helper()
	applied := make(chan error, 1)
	go func() { applied <- h.apply(ctx) }()
	waitForWaitingSession(t, ctx, h.conn, applied)
	return applied
}

// indexes returns whether each index of the table is valid.
func (h *heldTable) indexes(t *testing.T, ctx context.Context) map[string]bool {
	t.Helper()
	rows, err := h.conn.Query(ctx, `SELECT c.relname, i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE i.indrelid = 'app.t'::regclass`)
	require.NoError(t, err)
	valid := map[string]bool{}
	var name string
	var ok bool
	_, err = pgx.ForEachRow(rows, []any{&name, &ok}, func() error {
		valid[name] = ok
		return nil
	})
	require.NoError(t, err)
	return valid
}

// @spec components/infrastructure/backend/process/database-waits "Table in use during a migration"
func TestMigration_TableInUse(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), failureLimit)
	defer cancel()
	h := newHeldTable(t, ctx, lockLimit+"\nALTER TABLE t ADD COLUMN a int;\n")
	applied := h.start(t, ctx)

	// This call waits behind the migration, although it could share the table
	// with the change that holds it.
	callCtx, cancelCall := context.WithTimeout(ctx, 20*time.Second)
	defer cancelCall()
	_, err := h.conn.Exec(callCtx, `SELECT count(*) FROM t`)
	require.NoError(t, err, "the call goes on while the table is still held")
	select {
	case err := <-applied:
		require.ErrorContains(t, err, "55P03")
	case <-time.After(20 * time.Second):
		require.Fail(t, "the migration still waits")
	}

	var columns int
	require.NoError(t, h.conn.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = 'app' AND table_name = 't'`).Scan(&columns))
	assert.Equal(t, 1, columns, "nothing of the migration is stored")

	// The operator's next try has the limit too, and ends once the table is free.
	require.ErrorContains(t, h.apply(ctx), "55P03")
	require.NoError(t, h.holder.Commit(ctx))
	require.NoError(t, h.apply(ctx))
}

// replaceIndex replaces the index t_old while calls go on changing the table.
const replaceIndex = `-- atlas:txmode none

CREATE INDEX CONCURRENTLY "t_new" ON "t" ("id");
DROP INDEX CONCURRENTLY IF EXISTS "t_old";
`

// @spec components/infrastructure/backend/process/database-waits "Index built while a change is open"
func TestMigration_IndexBuiltWhileAChangeIsOpen(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), failureLimit)
	defer cancel()
	h := newHeldTable(t, ctx, replaceIndex)
	applied := h.start(t, ctx)

	select {
	case err := <-applied:
		require.Fail(t, "the migration did not wait for the change", "it ended with: %v", err)
	case <-time.After(6 * time.Second):
	}
	require.NoError(t, h.holder.Commit(ctx))

	require.NoError(t, <-applied)
	assert.Equal(t, map[string]bool{"t_new": true}, h.indexes(t, ctx))
}

// @spec components/infrastructure/backend/process/database-waits "Index build that was interrupted"
func TestMigration_InterruptedIndexBuild(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), failureLimit)
	defer cancel()
	h := newHeldTable(t, ctx, replaceIndex)
	applied := h.start(t, ctx)
	_, err := h.conn.Exec(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity
		WHERE datname = current_database() AND query LIKE 'CREATE INDEX CONCURRENTLY%'`)
	require.NoError(t, err)
	require.NoError(t, h.holder.Commit(ctx))
	require.Error(t, <-applied)

	err = h.apply(ctx)

	require.ErrorContains(t, err, `"t_new" already exists`)
	assert.Equal(t, map[string]bool{"t_old": true, "t_new": false}, h.indexes(t, ctx), "the old index stays")

	// Without the index that was cut, the migration builds it again and ends.
	_, err = h.conn.Exec(ctx, `DROP INDEX t_new`)
	require.NoError(t, err)
	require.NoError(t, h.apply(ctx))
	assert.Equal(t, map[string]bool{"t_new": true}, h.indexes(t, ctx))
}

package testutil

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// NewDatabaseAt returns a database of the test's own on the integration-test
// PostgreSQL that holds the migrations of k8s/atlas/base/migrations up to and
// including version, and no other data. It is for tests of one migration:
// they start at the version before it, load rows and then apply it with
// atlas, which finds the revisions of the earlier ones recorded.
//
// The database is a copy of a template that stays on the server between runs.
// The template's name covers the names and contents of the migrations it
// holds, so checkouts with the same history share it and a changed migration
// gets a new one. A missing template is built from the one with the longest
// part of the same history, so atlas applies only the migrations in between.
// `make test-db-clean` removes the templates older than a day; the next test
// that needs one builds it again.
//
// The copy is dropped when the test ends, whether it passes or not.
func NewDatabaseAt(t testing.TB, version string) TestDatabase {
	t.Helper()
	ctx := context.Background()
	dir := migrationsDir(t)
	history, err := migrationHistory(dir, version)
	if err != nil {
		t.Fatalf("%v", err)
	}
	admin := connectAdmin(t)
	template := history[len(history)-1]
	ready, err := templateReady(ctx, admin, template.database)
	if err != nil {
		t.Fatalf("%v", err)
	}
	if !ready {
		if err := buildTemplate(ctx, admin, dir, history); err != nil {
			t.Fatalf("build the template of migration %s: %v", version, err)
		}
	}
	// scripts/test-postgres.sh clean tells copies from templates by _inst_,
	// and removes those a killed test left behind.
	return createDatabase(t, admin, template.database+"_inst_"+randomHex()[:12], template.database)
}

// LatestMigration returns the version of the last migration of
// k8s/atlas/base/migrations.
func LatestMigration(t testing.TB) string {
	t.Helper()
	files, err := migrationFiles(migrationsDir(t))
	if err != nil {
		t.Fatalf("%v", err)
	}
	return migrationVersion(files[len(files)-1])
}

// migrationPoint is one version of the migration history and the name of the
// template database that holds the history up to it.
type migrationPoint struct {
	version  string
	database string
}

// migrationHistory returns the points of the migrations in dir up to and
// including version, in the order atlas applies them. It fails when no
// migration has that version.
func migrationHistory(dir, version string) ([]migrationPoint, error) {
	files, err := migrationFiles(dir)
	if err != nil {
		return nil, err
	}
	sum := sha256.New()
	var history []migrationPoint
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		// The lengths keep two different histories from giving the same bytes.
		_, _ = fmt.Fprintf(sum, "%s %d\n", filepath.Base(f), len(b))
		_, _ = sum.Write(b)
		v := migrationVersion(f)
		history = append(history, migrationPoint{
			version: v,
			// 16 of the 32 bytes: a database name holds 63 characters, and
			// the copies append a suffix.
			database: "testdb_tpl_" + hex.EncodeToString(sum.Sum(nil)[:16]),
		})
		if v == version {
			return history, nil
		}
	}
	return nil, fmt.Errorf("no migration in %s has the version %q", dir, version)
}

// migrationFiles returns the paths of the migrations in dir in the order
// atlas applies them.
func migrationFiles(dir string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no migrations in %s", dir)
	}
	slices.Sort(files)
	return files, nil
}

// migrationVersion returns the version in a migration's file name,
// <version>_<name>.sql.
func migrationVersion(file string) string {
	version, _, _ := strings.Cut(strings.TrimSuffix(filepath.Base(file), ".sql"), "_")
	return version
}

// templateReady reports whether the template database exists and is complete:
// [buildTemplate] flags it as a template only after its last step.
func templateReady(ctx context.Context, admin *sql.DB, name string) (bool, error) {
	var ready bool
	err := admin.QueryRowContext(ctx, `SELECT datistemplate FROM pg_database WHERE datname = $1`, name).Scan(&ready)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look up the template %s: %w", name, err)
	}
	return ready, nil
}

// buildTemplate creates the template of the last point of history. It holds
// the lock of [LockMigrations] and does nothing when another test finished
// the same template while it waited.
func buildTemplate(ctx context.Context, admin *sql.DB, dir string, history []migrationPoint) error {
	unlock, err := lockMigrations(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	target := history[len(history)-1]
	// template1 stands for the empty history.
	base := "template1"
	for i, point := range slices.Backward(history) {
		ready, err := templateReady(ctx, admin, point.database)
		if err != nil {
			return err
		}
		if !ready {
			continue
		}
		if i == len(history)-1 {
			return nil
		}
		base = point.database
		break
	}

	// A test killed while it built the template leaves an unflagged one.
	if _, err := admin.ExecContext(ctx, `DROP DATABASE IF EXISTS "`+target.database+`" WITH (FORCE)`); err != nil {
		return fmt.Errorf("drop the unfinished template: %w", err)
	}
	if _, err := admin.ExecContext(ctx, `CREATE DATABASE "`+target.database+`" TEMPLATE "`+base+`"`); err != nil {
		return fmt.Errorf("copy %s: %w", base, err)
	}
	if err := fillTemplate(ctx, dir, target); err != nil {
		_, dropErr := admin.ExecContext(ctx, `DROP DATABASE "`+target.database+`" WITH (FORCE)`)
		return errors.Join(err, dropErr)
	}
	if _, err := admin.ExecContext(ctx, `ALTER DATABASE "`+target.database+`" WITH is_template true`); err != nil {
		return fmt.Errorf("flag the template: %w", err)
	}
	return nil
}

// fillTemplate applies the migrations up to the target to its database, with
// search_path=app as in production, and removes the privileges of IAM roles.
func fillTemplate(ctx context.Context, dir string, target migrationPoint) error {
	url := TestDatabase{Port: DatabasePort(), Name: target.database}.URL("app")
	out, err := exec.CommandContext(ctx, "atlas", "migrate", "apply",
		"--url", url, "--dir", "file://"+dir, "--to-version", target.version).CombinedOutput()
	if err != nil {
		return fmt.Errorf("atlas migrate apply: %w: %s", err, out)
	}
	db, err := sql.Open("pgx", url)
	if err != nil {
		return fmt.Errorf("connect to the template: %w", err)
	}
	return errors.Join(dropIAMPrivileges(ctx, db), db.Close())
}

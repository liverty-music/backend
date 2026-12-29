//go:build !race

package dbprivilege_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/testutil/dbprivilege"
)

// exampleRole is a role of the test's own on a database with the tables
// app.things and app.notes.
func exampleRole(t *testing.T, grants ...string) (*dbprivilege.Planner, string) {
	t.Helper()
	ctx := context.Background()
	db := testutil.NewEmptyDatabase(t)
	conn, err := pgx.Connect(ctx, db.URL("app"))
	require.NoError(t, err)
	role := "example_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	// Registered after the database, so it runs before the database is
	// dropped.
	t.Cleanup(func() {
		ctx := context.Background()
		_, err := conn.Exec(ctx, "DROP OWNED BY "+role+"; DROP ROLE "+role)
		assert.NoError(t, err)
		assert.NoError(t, conn.Close(ctx))
	})
	_, err = conn.Exec(ctx, `
		CREATE SCHEMA app;
		CREATE TABLE app.things (id uuid PRIMARY KEY, name text, note text);
		CREATE TABLE app.notes (id uuid PRIMARY KEY);
		CREATE ROLE `+role+` NOLOGIN`)
	require.NoError(t, err)
	for _, grant := range grants {
		_, err := conn.Exec(ctx, "GRANT "+grant+" TO "+role)
		require.NoError(t, err)
	}
	planner, err := dbprivilege.NewPlanner(ctx, db.URL("app"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = planner.Close(context.Background()) })
	return planner, role
}

// reachOf is what the example program testdata/name can do.
func reachOf(t *testing.T, name string) dbprivilege.Reach {
	t.Helper()
	program, err := dbprivilege.Load(".", "./testdata/"+name)
	require.NoError(t, err)
	reach, err := program.Reach(dbprivilege.Root{Package: "internal/testutil/dbprivilege/testdata/" + name, Name: "main"})
	require.NoError(t, err)
	return reach
}

func findingsOf(t *testing.T, planner *dbprivilege.Planner, role string, reach dbprivilege.Reach) []string {
	t.Helper()
	ctx := context.Background()
	needs, failed := planner.Needs(ctx, reach)
	require.Empty(t, failed)
	grants, err := planner.Grants(ctx, role)
	require.NoError(t, err)
	return dbprivilege.Compare(role, needs, grants, nil)
}

func TestCompare(t *testing.T) {
	t.Parallel()

	t.Run("code that uses a table without the privilege", func(t *testing.T) {
		t.Parallel()
		planner, role := exampleRole(t, "USAGE ON SCHEMA app")

		findings := findingsOf(t, planner, role, reachOf(t, "reads"))

		require.Len(t, findings, 1)
		assert.Contains(t, findings[0], role+" lacks a privilege")
		assert.Contains(t, findings[0], "GRANT SELECT ON app.things TO "+role)
		assert.Contains(t, findings[0], "testdata/reads.read")
	})

	t.Run("code that no longer uses a table", func(t *testing.T) {
		t.Parallel()
		planner, role := exampleRole(t, "USAGE ON SCHEMA app", "SELECT ON app.things", "SELECT, UPDATE (id) ON app.notes")

		findings := findingsOf(t, planner, role, reachOf(t, "reads"))

		require.Len(t, findings, 2)
		assert.Contains(t, findings[0], "REVOKE SELECT ON app.notes FROM "+role)
		assert.Contains(t, findings[1], "REVOKE UPDATE (id) ON app.notes FROM "+role)
	})

	t.Run("an exemption lets a surplus privilege stay until it is no longer one", func(t *testing.T) {
		t.Parallel()
		planner, role := exampleRole(t, "USAGE ON SCHEMA app", "SELECT ON app.things", "DELETE ON app.things")
		ctx := context.Background()
		needs, _ := planner.Needs(ctx, reachOf(t, "reads"))
		grants, err := planner.Grants(ctx, role)
		require.NoError(t, err)
		waiting := []dbprivilege.Exemption{{Role: role, Privilege: dbprivilege.Privilege{Action: "DELETE", Object: "app.things"}, Reason: "until the next release"}}

		assert.Empty(t, dbprivilege.Compare(role, needs, grants, waiting))

		findings := dbprivilege.Compare(role, needs, grants[:0], waiting)
		assert.Condition(t, func() bool {
			return strings.Contains(strings.Join(findings, "\n"), "exemption for DELETE ON app.things is no longer needed")
		}, findings)
	})

	t.Run("statements named as the backend names them", func(t *testing.T) {
		t.Parallel()
		planner, role := exampleRole(t,
			"USAGE ON SCHEMA app", "SELECT, DELETE, UPDATE (name) ON app.things", "INSERT ON app.notes")
		reach := reachOf(t, "written")

		assert.Empty(t, reach.Unknown)
		assert.Empty(t, findingsOf(t, planner, role, reach))
	})

	t.Run("a statement passed on by a promoted method", func(t *testing.T) {
		t.Parallel()

		reach := reachOf(t, "forwarded")

		assert.Empty(t, reach.Unknown, "the method the compiler made has no statement of its own")
		require.Len(t, reach.Statements, 1)
		assert.Contains(t, reach.Statements[0].Func, "testdata/forwarded.read")
	})

	t.Run("a statement whose text cannot be worked out", func(t *testing.T) {
		t.Parallel()

		reach := reachOf(t, "unknown")

		require.Len(t, reach.Unknown, 1)
		assert.Contains(t, reach.Unknown[0], "testdata/unknown.run")
	})
}

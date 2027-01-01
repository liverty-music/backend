//go:build !race

package dbprivilege_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/testutil/dbprivilege"
)

// workflowWorker is the only process that reaches the records of the workflow
// engine. Their SQL belongs to DBOS, so its role holds all four privileges on
// every table of schema dbos instead of what a plan names (design decision 2).
const workflowWorker = "workflow-worker"

// waiting are the privileges that a release still running uses and the code no
// longer does. A migration applies on merge, before the images change, so a
// privilege is revoked only after the release that stops using it. An entry
// that is no longer surplus fails the test.
var waiting = []dbprivilege.Exemption{
	{Role: "fan_api", Privilege: dbprivilege.Privilege{Action: "INSERT", Object: "app.follow_plans"}, Reason: storesFollowPlanInRequest},
	{Role: "fan_api", Privilege: dbprivilege.Privilege{Action: "UPDATE", Object: "app.follow_plans", Column: "next_tier"}, Reason: storesFollowPlanInRequest},
	{Role: "fan_api", Privilege: dbprivilege.Privilege{Action: "UPDATE", Object: "app.follow_plans", Column: "period_end_time"}, Reason: storesFollowPlanInRequest},
	{Role: "fan_api", Privilege: dbprivilege.Privilege{Action: "UPDATE", Object: "app.follow_plans", Column: "provider_customer_id"}, Reason: storesFollowPlanInRequest},
	{Role: "fan_api", Privilege: dbprivilege.Privilege{Action: "UPDATE", Object: "app.follow_plans", Column: "provider_subscription_id"}, Reason: storesFollowPlanInRequest},
	{Role: "fan_api", Privilege: dbprivilege.Privilege{Action: "UPDATE", Object: "app.follow_plans", Column: "status"}, Reason: storesFollowPlanInRequest},
	{Role: "fan_api", Privilege: dbprivilege.Privilege{Action: "UPDATE", Object: "app.follow_plans", Column: "tier"}, Reason: storesFollowPlanInRequest},
}

// storesFollowPlanInRequest: Subscribe of the running release stores the
// FollowPlan in the fan API; since start-follow-plan the workflow worker does.
const storesFollowPlanInRequest = "Subscribe of the release before start-follow-plan"

// processes returns the roots of every backend process that uses the database,
// by its name. Its role is the name with underscores. Each job under cmd/job
// is one, so a new job fails the test until a migration creates its role.
func processes(program *dbprivilege.Program) map[string][]dbprivilege.Root {
	api := func(servers ...string) []dbprivilege.Root {
		var roots []dbprivilege.Root
		for _, name := range append(servers, "buildServing") {
			roots = append(roots, dbprivilege.Root{Package: "internal/di", Type: "apiWiring", Name: name})
		}
		return roots
	}
	processes := map[string][]dbprivilege.Root{
		"fan-api":               api("consumerServer", "webhookServer"),
		"admin-console-api":     append(api("adminServer"), dbprivilege.Root{Package: "internal/di", Name: "startOrganizerReconciler"}),
		"organizer-console-api": api("organizerServer"),
		"reception-api":         api("receptionServer"),
		workflowWorker:          {{Package: "cmd/worker", Name: "main"}},
	}
	for _, path := range program.Packages() {
		if job, ok := strings.CutPrefix(path, "cmd/job/"); ok {
			processes[job] = []dbprivilege.Root{{Package: path, Name: "main"}}
		}
	}
	return processes
}

// Each process's role holds exactly the privileges its code needs, and no
// privilege reaches a process another way.
// @spec components/infrastructure/backend/process/database-privileges "Process changes data outside its work"
// @spec components/infrastructure/backend/process/database-privileges "Process changes a column outside its work"
// @spec components/infrastructure/backend/process/database-privileges "Process reads data outside its work"
func TestRolesHoldWhatTheCodeUses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	program, err := dbprivilege.Load("../../..", "./cmd/api", "./cmd/worker", "./cmd/job/...", "./internal/...", "./pkg/...")
	require.NoError(t, err)
	planner, err := dbprivilege.NewPlanner(ctx, testutil.NewDatabase(t).URL("app"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = planner.Close(context.Background()) })

	processes := processes(program)
	var roles []string
	for process := range processes {
		roles = append(roles, strings.ReplaceAll(process, "-", "_"))
	}
	unintended, err := planner.Unintended(ctx, roles)
	require.NoError(t, err)
	assert.Empty(t, unintended, "privileges that no process may have: revoke them in the migration that adds them")
	assert.Len(t, processes, 15, "a new or removed process needs a change of this count and of its role")
	for process, roots := range processes {
		reach, err := program.Reach(roots...)
		require.NoError(t, err, process)
		assert.Empty(t, reach.Unknown, "%s: statements whose text cannot be worked out", process)

		needs, failed := planner.Needs(ctx, reach)
		assert.Empty(t, failed, "%s: statements PostgreSQL cannot plan", process)

		role := strings.ReplaceAll(process, "-", "_")
		grants, err := planner.Grants(ctx, role)
		require.NoError(t, err)

		if process == workflowWorker {
			// The worker starts and awaits workflows with DBOS itself, on its
			// records. The analysis also finds the functions, because a call
			// of an interface method reaches every implementation.
			delete(needs, dbprivilege.Privilege{Action: "EXECUTE", Object: "app.read_workflow_result"})
			needs, grants = engineRecords(t, ctx, planner, needs, grants)
		} else {
			assert.Empty(t, reach.UnknownStarts, "%s: workflow names that cannot be worked out", process)
			for _, start := range reach.Starts {
				function := "app.start_" + strings.ReplaceAll(start.Workflow, "-", "_")
				needs[dbprivilege.Privilege{Action: "EXECUTE", Object: function}] = start.Func
			}
		}
		for _, finding := range dbprivilege.Compare(role, needs, grants, waiting) {
			t.Error(finding)
		}
	}
}

// engineRecords replaces what the plans name in schema dbos by all four
// privileges on every table of it.
func engineRecords(t *testing.T, ctx context.Context, planner *dbprivilege.Planner, needs map[dbprivilege.Privilege]string, grants []dbprivilege.Privilege) (map[dbprivilege.Privilege]string, []dbprivilege.Privilege) {
	t.Helper()
	for need := range needs {
		if need.Object == "dbos" || strings.HasPrefix(need.Object, "dbos.") {
			delete(needs, need)
		}
	}
	tables := planner.Tables("dbos")
	require.NotEmpty(t, tables)
	needs[dbprivilege.Privilege{Action: "USAGE", Object: "dbos"}] = "DBOS"
	for _, table := range tables {
		for _, action := range []string{"SELECT", "INSERT", "UPDATE", "DELETE"} {
			needs[dbprivilege.Privilege{Action: action, Object: table}] = "DBOS"
		}
	}
	return needs, grants
}

// The database refuses a process what its work does not use.
// @spec components/infrastructure/backend/process/database-privileges "Process changes data outside its work"
// @spec components/infrastructure/backend/process/database-privileges "Process changes a column outside its work"
// @spec components/infrastructure/backend/process/database-privileges "Process reads data outside its work"
// @spec components/infrastructure/backend/process/database-privileges "Table added"
// @spec components/infrastructure/backend/process/database-privileges "Process writes the records of the workflow engine"
func TestRolesAreRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, testutil.NewDatabase(t).URL("app"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	_, err = conn.Exec(ctx, "CREATE TABLE app.added (id uuid PRIMARY KEY)")
	require.NoError(t, err)

	refused := map[string]struct{ role, sql string }{
		"the fan API changes a Settlement":                {"fan_api", "UPDATE settlements SET status = 1"},
		"a job changes the name of a Venue":               {"venue_coordinates_refresh", "UPDATE venues SET name = 'x'"},
		"a job other than the reminders reads a User":     {"venue_coordinates_refresh", "SELECT * FROM users"},
		"a process reads a table added later":             {"fan_api", "SELECT * FROM added"},
		"an API server reads a workflow record":           {"fan_api", "SELECT * FROM dbos.workflow_status"},
		"a scheduled job deletes a workflow record":       {"sales_reminders", "DELETE FROM dbos.workflow_status"},
		"the workflow worker alters the engine's records": {"workflow_worker", "TRUNCATE dbos.workflow_status"},
	}
	for name, tt := range refused {
		t.Run(name, func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			require.NoError(t, err)
			defer func() { require.NoError(t, tx.Rollback(ctx)) }()
			_, err = tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{tt.role}.Sanitize())
			require.NoError(t, err)

			_, err = tx.Exec(ctx, tt.sql)

			pgErr, ok := errors.AsType[*pgconn.PgError](err)
			require.True(t, ok, "error %v", err)
			assert.Equal(t, "42501", pgErr.Code)
		})
	}
}

// A privilege that reaches a process without its role is reported.
func TestUnintendedPrivilegesAreReported(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testutil.NewDatabase(t).URL("app")
	conn, err := pgx.Connect(ctx, url)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	planner, err := dbprivilege.NewPlanner(ctx, url)
	require.NoError(t, err)
	t.Cleanup(func() { _ = planner.Close(context.Background()) })
	for _, sql := range []string{
		"CREATE FUNCTION app.added() RETURNS int LANGUAGE sql AS 'SELECT 1'",
		"GRANT SELECT ON app.venues TO PUBLIC",
		"ALTER DEFAULT PRIVILEGES IN SCHEMA app GRANT SELECT ON TABLES TO fan_api",
	} {
		_, err := conn.Exec(ctx, sql)
		require.NoError(t, err, sql)
	}

	findings, err := planner.Unintended(ctx, []string{"fan_api"})

	require.NoError(t, err)
	assert.Equal(t, []string{
		"PUBLIC holds EXECUTE on function app.added()",
		"PUBLIC holds SELECT on relation app.venues",
		"fan_api holds the default privilege SELECT on r in schema app",
	}, findings)
}

package rdb_test

import (
	"context"
	"errors"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/testutil"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"uuid"
)

// Fake Cloud SQL IAM service-account roles. Cloud SQL names them
// `<name>@<project>.iam`, so they match the role patterns the grant
// migrations loop over. Roles belong to the whole server, and a role that
// another run left with privileges in some database can never be dropped;
// the project part is new on every run, so such a role never blocks this
// test.
var (
	grantsRoleProject   = "test-" + uuid.NewV7().String()[24:] + ".iam"
	grantsOrganizerRole = "organizer-console-api@" + grantsRoleProject
	grantsZitadelRole   = "zitadel@" + grantsRoleProject
	grantsReceptionRole = "reception-api@" + grantsRoleProject

	// grantsArtistHeroMirrorRole is the IAM user of the artist-hero-mirror job.
	grantsArtistHeroMirrorRole = "artist-hero-mirror@" + grantsRoleProject

	// grantsRetiredMediaConsumerRole is the IAM user of the retired
	// media-consumer worker. Its grants were revoked so Cloud SQL can drop it.
	grantsRetiredMediaConsumerRole = "media-consumer@" + grantsRoleProject

	// grantsHumanRole is a person's Cloud SQL IAM user: its name has no
	// `.iam` suffix, unlike a service account's.
	grantsHumanRole = "developer@" + strings.TrimSuffix(grantsRoleProject, ".iam") + ".example"

	// The IAM users of the APIs, the worker and the old shared account of the
	// jobs.
	grantsAdminRole   = "admin-console-api@" + grantsRoleProject
	grantsBackendRole = "backend-app@" + grantsRoleProject
	grantsFanRole     = "fan-api@" + grantsRoleProject

	// grantsWorkerRole is the IAM user of the workflow worker. As in
	// production, it is created after grantsBeforeWorkerVersion is applied, so
	// no earlier grant loop reaches it.
	grantsWorkerRole = "workflow-worker@" + grantsRoleProject

	// grantsRetiredSeriesImageConsumerRole is the IAM user of the retired
	// consumer that processed series images.
	grantsRetiredSeriesImageConsumerRole = "series-image-consumer@" + grantsRoleProject
)

const (
	// grantsProbeTable is created after every migration has run, to check the
	// default privileges a future table inherits.
	grantsProbeTable = "grants_probe"
	// grantsRevisionTable is Atlas's migration history, which only the
	// owner of the schema may write.
	grantsRevisionTable = "atlas_schema_revisions"
	// grantsBeforeWorkerVersion is the last migration production had applied
	// when Pulumi created the workflow-worker user;
	// 20261223110000_grant_workflow_worker.sql is the next one.
	grantsBeforeWorkerVersion = "20261223014300"
)

// grantsVenueJobRole and grantsReminderJobRole are the IAM users of two
// scheduled jobs. Pulumi creates them after the revoke, so no migration ever
// granted to them.
var (
	grantsVenueJobRole    = "venue-coordinates-refresh@" + grantsRoleProject
	grantsReminderJobRole = "sales-reminders@" + grantsRoleProject
)

// grantsServiceUsers are the IAM users of service accounts that exist while
// the migrations run.
var grantsServiceUsers = []string{
	grantsAdminRole,
	grantsBackendRole,
	grantsFanRole,
	grantsWorkerRole,
	grantsOrganizerRole,
	grantsReceptionRole,
	grantsZitadelRole,
	grantsArtistHeroMirrorRole,
	grantsRetiredMediaConsumerRole,
	grantsRetiredSeriesImageConsumerRole,
}

// grantsProcessRoles are the database roles Pulumi assigns to the users.
var grantsProcessRoles = map[string]string{
	grantsAdminRole:       "admin_console_api",
	grantsFanRole:         "fan_api",
	grantsWorkerRole:      "workflow_worker",
	grantsOrganizerRole:   "organizer_console_api",
	grantsReceptionRole:   "reception_api",
	grantsVenueJobRole:    "venue_coordinates_refresh",
	grantsReminderJobRole: "sales_reminders",
}

// TestMigrationGrants_IAMRoles applies every Atlas migration to a scratch
// database in which the IAM service-account users already exist, as they do in
// production, then gives each the database role of its process and checks what
// they and the humans' users can do. It fails when a migration grants to a
// service account's user directly (for example a `%@%.iam` loop). What each
// process's own role holds is compared with its code by
// internal/testutil/dbprivilege.
//
// @spec components/infrastructure/backend/process/database-privileges "Two scheduled jobs run"
// @spec components/infrastructure/backend/process/database-privileges "Process changes data outside its work"
// @spec components/infrastructure/backend/process/database-privileges "Process changes a column outside its work"
// @spec components/infrastructure/backend/process/database-privileges "Process reads data outside its work"
// @spec components/infrastructure/backend/process/database-privileges "Table added"
// @spec components/infrastructure/backend/process/database-privileges "Process writes the records of the workflow engine"
func TestMigrationGrants_IAMRoles(t *testing.T) {
	// Parallel with the other tests: its roles and its database are named
	// for this run, and it holds the migration lock while its roles exist.
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	conn := setupGrantsDatabase(t, db, ctx)

	tables := listAppTables(t, ctx, conn)
	require.Contains(t, tables, grantsProbeTable)

	// as runs sql signed in as user, in a transaction that is rolled back.
	as := func(t *testing.T, user, sql string, args ...any) error {
		t.Helper()
		tx, err := conn.Begin(ctx)
		require.NoError(t, err)
		defer func() { require.NoError(t, tx.Rollback(ctx)) }()
		_, err = tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{user}.Sanitize())
		require.NoError(t, err)
		_, err = tx.Exec(ctx, sql, args...)
		return err
	}
	refused := func(t *testing.T, user, sql string) {
		t.Helper()
		pgErr, ok := errors.AsType[*pgconn.PgError](as(t, user, sql))
		require.True(t, ok, "%s runs %s", user, sql)
		assert.Equal(t, "42501", pgErr.Code, "%s: %s", sql, pgErr.Message)
	}

	t.Run("no service account user holds a privilege of its own", func(t *testing.T) {
		for _, user := range grantsServiceUsers {
			assert.Empty(t, listPrivileges(t, ctx, conn, user), user)
		}
	})

	t.Run("a user without a process role reaches nothing", func(t *testing.T) {
		for _, user := range []string{grantsBackendRole, grantsZitadelRole, grantsArtistHeroMirrorRole, grantsRetiredMediaConsumerRole} {
			refused(t, user, "SELECT * FROM app.users")
			refused(t, user, "SELECT * FROM musicbrainz.artists")
			refused(t, user, "SELECT * FROM dbos.workflow_status")
		}
	})

	t.Run("a user does the work of its role and no other", func(t *testing.T) {
		assert.NoError(t, as(t, grantsFanRole, "SELECT * FROM app.users"))
		refused(t, grantsFanRole, "UPDATE app.settlements SET status = 1")

		assert.NoError(t, as(t, grantsReminderJobRole, "SELECT id FROM app.users"))
		refused(t, grantsVenueJobRole, "SELECT * FROM app.users")
		refused(t, grantsVenueJobRole, "UPDATE app.venues SET name = 'x'")

		for user := range grantsProcessRoles {
			refused(t, user, "SELECT * FROM app."+grantsProbeTable)
		}
	})

	t.Run("only the workflow worker reaches the records of the workflow engine", func(t *testing.T) {
		for user := range grantsProcessRoles {
			if user == grantsWorkerRole {
				continue
			}
			refused(t, user, "SELECT * FROM dbos.workflow_status")
			refused(t, user, "DELETE FROM dbos.workflow_status")
			refused(t, user, "SELECT dbos.enqueue_workflow(workflow_name => 'refund-order', queue_name => 'workflows')")
		}
		assert.NoError(t, as(t, grantsWorkerRole, "SELECT * FROM dbos.workflow_status"))
		assert.NoError(t, as(t, grantsWorkerRole, "DELETE FROM dbos.workflow_status"))
		refused(t, grantsWorkerRole, "TRUNCATE dbos.workflow_status")
	})

	// PUBLIC executes no function of an extension after the revoke: a
	// trigram index and an exclusion constraint of btree_gist must still work.
	t.Run("indexes of extensions work without EXECUTE on their functions", func(t *testing.T) {
		assert.False(t, canExecute(t, ctx, conn, grantsFanRole, "app.similarity(text, text)"))

		tx, err := conn.Begin(ctx)
		require.NoError(t, err)
		defer func() { require.NoError(t, tx.Rollback(ctx)) }()
		for _, sql := range []string{
			"CREATE TABLE app.gist_probe (id uuid, during int4range, EXCLUDE USING gist (id WITH =, during WITH &&))",
			"CREATE TABLE app.trgm_probe (term text)",
			"CREATE INDEX ON app.trgm_probe USING gin (term app.gin_trgm_ops)",
			"GRANT SELECT, INSERT ON app.gist_probe, app.trgm_probe TO " + pgx.Identifier{grantsFanRole}.Sanitize(),
			"SET LOCAL ROLE " + pgx.Identifier{grantsFanRole}.Sanitize(),
			"SET LOCAL enable_seqscan = off",
			"INSERT INTO app.gist_probe VALUES ('0192f6a0-0000-7000-8000-0000000000dd', int4range(1, 2))",
			"INSERT INTO app.trgm_probe VALUES ('sakanaction')",
			"SELECT * FROM app.trgm_probe WHERE term LIKE '%kana%'",
		} {
			_, err := tx.Exec(ctx, sql)
			require.NoError(t, err, sql)
		}
	})

	t.Run("a role with only EXECUTE records announcements", func(t *testing.T) {
		record := `SELECT app.record_announcements($1, now(), '{}', ARRAY['0192f6a0-0000-7000-8000-0000000000cc'], ARRAY[''], ARRAY[''])`
		assert.NoError(t, as(t, grantsReceptionRole, record, "TICKET.admitted"))
	})

	t.Run("no IAM role or app_writer changes the Atlas migration history", func(t *testing.T) {
		require.Contains(t, tables, grantsRevisionTable)
		for _, role := range append([]string{"app_writer", grantsHumanRole, grantsVenueJobRole, grantsReminderJobRole}, grantsServiceUsers...) {
			for _, privilege := range []string{"INSERT", "UPDATE", "DELETE", "TRUNCATE"} {
				assert.False(t, hasTablePrivilege(t, ctx, conn, role, grantsRevisionTable, privilege), "%s on the revision table by %s", privilege, role)
			}
		}
	})

	// 20261205081444_grant_human_iam_users_readonly_all_schemas.sql
	t.Run("a human IAM user reads every table of every schema and writes none", func(t *testing.T) {
		role := grantsHumanRole
		for _, schema := range []string{"app", "dbos", "musicbrainz"} {
			assert.True(t, hasSchemaPrivilege(t, ctx, conn, role, schema, "USAGE"), "USAGE on schema %s", schema)
			tables := listTables(t, ctx, conn, schema)
			require.NotEmpty(t, tables, "no table in schema %s", schema)
			for _, table := range tables {
				assert.True(t, hasTablePrivilegeIn(t, ctx, conn, role, schema, table, "SELECT"), "SELECT on %s.%s", schema, table)
				for _, privilege := range []string{"INSERT", "UPDATE", "DELETE", "TRUNCATE", "REFERENCES", "TRIGGER"} {
					assert.False(t, hasTablePrivilegeIn(t, ctx, conn, role, schema, table, privilege), "%s on %s.%s", privilege, schema, table)
				}
			}
		}
		assert.True(t, hasTablePrivilege(t, ctx, conn, role, grantsProbeTable, "SELECT"), "default privileges reach a table created later")
	})

	// 20261205094039_create_app_writer_role.sql
	t.Run("a human IAM user writes app only after SET ROLE app_writer", func(t *testing.T) {
		const writer = "app_writer"
		for _, table := range listTables(t, ctx, conn, "app") {
			for _, privilege := range []string{"SELECT", "INSERT", "UPDATE", "DELETE"} {
				want := privilege == "SELECT" || table != grantsRevisionTable
				assert.Equal(t, want, hasTablePrivilege(t, ctx, conn, writer, table, privilege), "%s on app.%s", privilege, table)
			}
			assert.False(t, hasTablePrivilege(t, ctx, conn, writer, table, "TRUNCATE"), "TRUNCATE on app.%s", table)
		}
		assert.False(t, hasSchemaPrivilege(t, ctx, conn, writer, "app", "CREATE"), "CREATE on schema app")
		assert.False(t, hasSchemaPrivilege(t, ctx, conn, writer, "dbos", "USAGE"), "USAGE on schema dbos")

		tx, err := conn.Begin(ctx)
		require.NoError(t, err)
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		_, err = tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{grantsHumanRole}.Sanitize())
		require.NoError(t, err)
		insert := "INSERT INTO app." + grantsProbeTable + " (id) VALUES ('0192f6a0-0000-7000-8000-0000000000bb')"
		_, err = tx.Exec(ctx, "SAVEPOINT s")
		require.NoError(t, err)
		_, err = tx.Exec(ctx, insert)
		require.ErrorContains(t, err, "permission denied", "the user's own privileges only read")
		_, err = tx.Exec(ctx, "ROLLBACK TO SAVEPOINT s")
		require.NoError(t, err)
		_, err = tx.Exec(ctx, "SET LOCAL ROLE "+writer)
		require.NoError(t, err)
		_, err = tx.Exec(ctx, insert)
		require.NoError(t, err)
		require.NoError(t, tx.Rollback(ctx))

		var options struct{ inherit, set bool }
		require.NoError(t, conn.QueryRow(ctx, `
			SELECT m.inherit_option, m.set_option FROM pg_auth_members m
			JOIN pg_roles r ON r.oid = m.roleid JOIN pg_roles u ON u.oid = m.member
			WHERE r.rolname = $1 AND u.rolname = $2`, writer, grantsHumanRole).Scan(&options.inherit, &options.set))
		assert.False(t, options.inherit, "the membership must not be inherited")
		assert.True(t, options.set, "the user can assume the role")
	})

	// The job's own queries run under its process role: a column or table the
	// role cannot read fails here, not in production (the other repository tests
	// run as a superuser).
	t.Run("artist-hero-mirror runs the job's repository calls under its process role", func(t *testing.T) {
		const artistID = "0192f6a0-0000-7000-8000-0000000000aa"
		_, err := conn.Exec(ctx, `INSERT INTO app.artists (id, name, mbid, fanart)
			VALUES ($1, 'Hero Role', '5b11f448-2d57-455b-8292-629df8357062', '{"artistbackground":[{"id":"10361","url":"https://assets.fanart.tv/a.jpg","likes":"1","lang":""}]}')`, artistID)
		require.NoError(t, err)

		cfg, err := pgxpool.ParseConfig(conn.Config().ConnString())
		require.NoError(t, err)
		cfg.MaxConns = 1
		cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
			_, err := c.Exec(ctx, "SET ROLE artist_hero_mirror")
			return err
		}
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		require.NoError(t, err)
		t.Cleanup(pool.Close)
		repo := rdb.NewArtistRepository(&rdb.Database{Pool: rdb.NewTracedPool(pool, "app", "localhost")}, nil)

		candidates, err := repo.ListHeroCandidates(ctx)
		require.NoError(t, err)
		require.Len(t, candidates, 1)
		assert.Equal(t, artistID, candidates[0].ID)
		assert.Nil(t, candidates[0].OrganizerID)

		require.NoError(t, repo.UpdateHero(ctx, artistID, new("10361")))
		var hero string
		require.NoError(t, conn.QueryRow(ctx, `SELECT hero_fanart_image_id FROM app.artists WHERE id = $1`, artistID).Scan(&hero))
		assert.Equal(t, "10361", hero)

		// Nothing else of the artist is writable by the role.
		_, err = pool.Exec(ctx, `UPDATE app.artists SET name = 'x' WHERE id = $1`, artistID)
		assert.Error(t, err)
	})

}

// setupGrantsDatabase creates the fake IAM roles and an empty database of the
// test's own, applies every migration to it with atlas as the Atlas Operator
// does, creates the probe table, and returns a connection to it. Cleanup
// drops the database and then the roles: dropping the database removes every
// privilege the roles hold, and no other migration runs while they exist
// (see [testutil.LockMigrations]), so DROP ROLE cannot fail on dependent
// objects.
//
// The database is not a copy of the template: the grant migrations must run
// while the roles exist, as they do in production.
func setupGrantsDatabase(t *testing.T, db *rdb.Database, ctx context.Context) *pgx.Conn {
	t.Helper()

	atlasPath, err := exec.LookPath("atlas")
	require.NoError(t, err, "atlas CLI is required to apply migrations")
	migrationsDir, err := filepath.Abs("../../../../k8s/atlas/base/migrations")
	require.NoError(t, err)

	// Released after the roles are dropped: cleanups run last first.
	testutil.LockMigrations(t)
	roles := append([]string{grantsHumanRole, grantsVenueJobRole, grantsReminderJobRole}, grantsServiceUsers...)
	// Registered before the database, so it runs after the database is
	// dropped: dropping the database removes the privileges the roles hold.
	t.Cleanup(func() {
		for _, role := range roles {
			_, err := db.Pool.Exec(context.Background(), "DROP ROLE IF EXISTS "+pgx.Identifier{role}.Sanitize())
			assert.NoError(t, err)
		}
	})
	scratch := testutil.NewEmptyDatabase(t)
	dsn := scratch.URL("app")
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close(context.Background())) })

	createRole := func(role string) {
		_, err := db.Pool.Exec(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()+" NOLOGIN")
		require.NoError(t, err)
	}
	applyMigrations := func(flags ...string) {
		args := append([]string{"migrate", "apply", "--url", dsn, "--dir", "file://" + migrationsDir}, flags...)
		out, err := exec.CommandContext(ctx, atlasPath, args...).CombinedOutput()
		require.NoError(t, err, "atlas migrate apply: %s", out)
	}
	later := []string{grantsWorkerRole, grantsVenueJobRole, grantsReminderJobRole}
	for _, role := range roles {
		if !slices.Contains(later, role) {
			createRole(role)
		}
	}
	applyMigrations("--to-version", grantsBeforeWorkerVersion)
	for _, role := range later {
		createRole(role)
	}
	applyMigrations()
	for user, role := range grantsProcessRoles {
		_, err := conn.Exec(ctx, "GRANT "+role+" TO "+pgx.Identifier{user}.Sanitize())
		require.NoError(t, err)
	}

	_, err = conn.Exec(ctx, "CREATE TABLE app."+grantsProbeTable+" (id UUID PRIMARY KEY, note TEXT)")
	require.NoError(t, err)
	return conn
}

// listPrivileges returns every privilege granted to role by name in the
// database, one line each: on schemas, tables and sequences, columns,
// functions, and as default privileges for objects created later.
func listPrivileges(t *testing.T, ctx context.Context, conn *pgx.Conn, role string) []string {
	t.Helper()
	rows, err := conn.Query(ctx, `
		WITH acls AS (
			SELECT 'schema ' || nspname AS object, nspacl AS acl FROM pg_namespace
			UNION ALL
			SELECT 'relation ' || oid::regclass, relacl FROM pg_class
			UNION ALL
			SELECT 'column ' || attrelid::regclass || '.' || attname, attacl FROM pg_attribute
			UNION ALL
			SELECT 'function ' || oid::regprocedure, proacl FROM pg_proc
			UNION ALL
			SELECT 'default ' || defaclnamespace::regnamespace || ' ' || defaclobjtype::text || ' by ' || defaclrole::regrole, defaclacl FROM pg_default_acl
		)
		SELECT object || ': ' || a.privilege_type || CASE WHEN a.is_grantable THEN ' with grant option' ELSE '' END
		FROM acls, aclexplode(acl) a
		WHERE a.grantee = (SELECT oid FROM pg_roles WHERE rolname = $1)
		ORDER BY 1`, role)
	require.NoError(t, err)
	privileges, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return privileges
}

func listAppTables(t *testing.T, ctx context.Context, conn *pgx.Conn) []string {
	t.Helper()
	rows, err := conn.Query(ctx, `SELECT tablename FROM pg_tables WHERE schemaname = 'app' ORDER BY tablename`)
	require.NoError(t, err)
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return tables
}

func listTables(t *testing.T, ctx context.Context, conn *pgx.Conn, schema string) []string {
	t.Helper()
	rows, err := conn.Query(ctx, `SELECT tablename FROM pg_tables WHERE schemaname = $1 ORDER BY tablename`, schema)
	require.NoError(t, err)
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return tables
}

func hasSchemaPrivilege(t *testing.T, ctx context.Context, conn *pgx.Conn, role, schema, privilege string) bool {
	t.Helper()
	var ok bool
	require.NoError(t, conn.QueryRow(ctx, `SELECT has_schema_privilege($1, $2, $3)`, role, schema, privilege).Scan(&ok))
	return ok
}

func hasTablePrivilegeIn(t *testing.T, ctx context.Context, conn *pgx.Conn, role, schema, table, privilege string) bool {
	t.Helper()
	var ok bool
	require.NoError(t, conn.QueryRow(ctx, `SELECT has_table_privilege($1, $2 || '.' || $3, $4)`, role, schema, table, privilege).Scan(&ok))
	return ok
}

func canExecute(t *testing.T, ctx context.Context, conn *pgx.Conn, role, function string) bool {
	t.Helper()
	var ok bool
	require.NoError(t, conn.QueryRow(ctx, `SELECT has_function_privilege($1, $2, 'EXECUTE')`, role, function).Scan(&ok))
	return ok
}

func hasTablePrivilege(t *testing.T, ctx context.Context, conn *pgx.Conn, role, table, privilege string) bool {
	t.Helper()
	var ok bool
	require.NoError(t, conn.QueryRow(ctx, `SELECT has_table_privilege($1, 'app.' || $2, $3)`, role, table, privilege).Scan(&ok))
	return ok
}

package rdb_test

import (
	"context"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/testutil"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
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

	// grantsAdminRole, grantsBackendRole and grantsFanRole keep full CRUD on
	// the app schema and reach the workflow tables.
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
	// when Pulumi created the workflow-worker role;
	// 20261223110000_grant_workflow_worker.sql is the next one.
	grantsBeforeWorkerVersion = "20261223014300"
)

// grantsReadWriteRoles keep full CRUD on the app schema.
var grantsReadWriteRoles = []string{
	grantsAdminRole,
	grantsBackendRole,
	grantsFanRole,
	grantsWorkerRole,
}

// organizerTableWrites is the write set of one app table for the
// organizer-console-api role. updateColumns lists the only columns it may
// UPDATE; table-level UPDATE is never granted.
type organizerTableWrites struct {
	insert        bool
	delete        bool
	updateColumns []string
}

// organizerWrites is every write the organizer server performs (see
// 20261008020000_restrict_organizer_console_api_and_zitadel_app_grants.sql,
// 20261009120000_grant_reception_api_and_restrict_organizer_console_api.sql,
// 20261010010000_grant_organizer_console_api_ticket_sales.sql,
// 20261011000000_unify_ticket_sales.sql and
// 20261013000100_grant_organizer_console_api_event_lifecycle.sql;
// 20261012000000_one_name_per_concept.sql and
// 20261012220000_rename_reception_links_to_scanners.sql rename the tables and
// columns, and the privileges follow them; 20261013000000_event_publish_state.sql
// drops the draft tables and the series state columns with their privileges;
// 20261029015006_remodel_ticket_sales.sql drops ticket_types with its
// privileges and grants the seat type, ticket stock and sale event writes;
// 20261126103923_drop_replaced_time_home_and_place_columns.sql drops the
// instant columns of events and ticket_sales with their privileges).
// Any other app table is SELECT-only for the role.
var organizerWrites = map[string]organizerTableWrites{
	"series": {insert: true, delete: true, updateColumns: []string{
		"title", "type", "source_url", "description", "visibility", "unlisted_token",
	}},
	"venues": {insert: true},
	"events": {insert: true, delete: true, updateColumns: []string{
		"series_id", "publish_state", "venue_id", "listed_venue_name", "local_event_date", "local_start_time", "local_open_time", "per_account_limit",
	}},
	"concert_artists":    {insert: true, delete: true},
	"ticket_journeys":    {insert: true},
	"concerts":           {insert: true},
	"concert_candidates": {delete: true},
	"series_images":      {insert: true},
	"payout_accounts":    {insert: true, updateColumns: []string{"provider_account_id", "status", "status_sync_time"}},
	"scanners":           {insert: true, updateColumns: []string{"status", "link_token", "revoke_time"}},
	"ticket_sales":       {insert: true, updateColumns: []string{"time_zone", "local_start_time", "local_end_time", "verification_requirement"}},
	"seat_types":         {insert: true, delete: true},
	"ticket_stocks":      {insert: true},
	"ticket_sale_events": {insert: true},
}

// receptionTableAccess is the access of the reception-api role to one app
// table. updateColumns lists the only columns it may UPDATE; table-level
// UPDATE is never granted.
type receptionTableAccess struct {
	selects bool
	// selectColumns lists the only columns it may SELECT when it may not
	// read the whole table.
	selectColumns []string
	insert        bool
	updateColumns []string
}

// receptionAccess is every read and write the reception server performs (see
// 20261009120000_grant_reception_api_and_restrict_organizer_console_api.sql;
// 20261012220000_rename_reception_links_to_scanners.sql renames reception_links
// to scanners and token to link_token, and the privileges follow them).
// The role has no privilege on any other app table.
var receptionAccess = map[string]receptionTableAccess{
	"scanners": {selects: true, updateColumns: []string{"status", "bound_public_key", "bind_time", "link_token"}},
	"events":   {selects: true},
	// 20261126060405_wall_clock_times.sql: an event's times are read in its
	// venue's time zone.
	"venues":             {selects: true},
	"wallet_public_keys": {selects: true},
	"tickets":            {selects: true, updateColumns: []string{"admit_time"}},
	"admissions":         {selects: true, insert: true},
	"rejected_scans":     {insert: true},
	// 20261226094951_refuse_being_sold_tickets.sql: Ticket.Admit refuses a
	// ticket whose listing is being sold.
	"resale_entries":  {selectColumns: []string{"id", "state"}},
	"resale_listings": {selectColumns: []string{"ticket_id", "status", "resale_entry_id"}},
}

// TestMigrationGrants_IAMRoles applies every Atlas migration to a scratch
// database in which the IAM service-account roles already exist, then checks
// the privileges each role ends up with on schema app. It fails when a
// migration (for example a generic `%@%.iam` grant loop) widens the
// organizer-console-api write set or the reception-api access, or gives
// zitadel or a retired consumer any app privilege.
func TestMigrationGrants_IAMRoles(t *testing.T) {
	// Parallel with the other tests: its roles and its database are named
	// for this run, and it holds the migration lock while its roles exist.
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	conn := setupGrantsDatabase(t, db, ctx)

	tables := listAppTables(t, ctx, conn)
	require.Contains(t, tables, grantsProbeTable)
	for table := range organizerWrites {
		require.Contains(t, tables, table, "organizer write table missing from schema app")
	}
	for table := range receptionAccess {
		require.Contains(t, tables, table, "reception table missing from schema app")
	}

	t.Run("organizer-console-api reads every table and writes only its write set", func(t *testing.T) {
		assert.True(t, hasSchemaUsage(t, ctx, conn, grantsOrganizerRole))
		for _, table := range tables {
			want := organizerWrites[table]
			assert.True(t, hasTablePrivilege(t, ctx, conn, grantsOrganizerRole, table, "SELECT"), "SELECT on %s", table)
			assert.Equal(t, want.insert, hasTablePrivilege(t, ctx, conn, grantsOrganizerRole, table, "INSERT"), "INSERT on %s", table)
			assert.Equal(t, want.delete, hasTablePrivilege(t, ctx, conn, grantsOrganizerRole, table, "DELETE"), "DELETE on %s", table)
			assert.False(t, hasTablePrivilege(t, ctx, conn, grantsOrganizerRole, table, "UPDATE"), "table-level UPDATE on %s", table)
			for _, privilege := range []string{"TRUNCATE", "REFERENCES", "TRIGGER"} {
				assert.False(t, hasTablePrivilege(t, ctx, conn, grantsOrganizerRole, table, privilege), "%s on %s", privilege, table)
			}
			for _, column := range listColumns(t, ctx, conn, table) {
				assert.Equal(t, slices.Contains(want.updateColumns, column),
					hasColumnPrivilege(t, ctx, conn, grantsOrganizerRole, table, column, "UPDATE"),
					"UPDATE on %s.%s", table, column)
			}
		}
		assert.False(t, hasAnySequencePrivilege(t, ctx, conn, grantsOrganizerRole), "sequence privilege")
	})

	t.Run("no IAM role or app_writer changes the Atlas migration history", func(t *testing.T) {
		require.Contains(t, tables, grantsRevisionTable)
		for _, role := range append([]string{"app_writer", grantsOrganizerRole, grantsZitadelRole, grantsReceptionRole, grantsRetiredMediaConsumerRole, grantsRetiredSeriesImageConsumerRole, grantsArtistHeroMirrorRole, grantsHumanRole}, grantsReadWriteRoles...) {
			for _, privilege := range []string{"INSERT", "UPDATE", "DELETE", "TRUNCATE"} {
				assert.False(t, hasTablePrivilege(t, ctx, conn, role, grantsRevisionTable, privilege), "%s on the revision table by %s", privilege, role)
			}
		}
	})

	t.Run("organizer-console-api cannot alter evidence or fan records", func(t *testing.T) {
		for _, table := range []string{"admissions", "rejected_scans", "orders", "users", "identity_verifications"} {
			assert.False(t, hasAnyColumnPrivilege(t, ctx, conn, grantsOrganizerRole, table, "UPDATE"), "UPDATE on %s", table)
			assert.False(t, hasTablePrivilege(t, ctx, conn, grantsOrganizerRole, table, "DELETE"), "DELETE on %s", table)
		}
	})

	t.Run("only organizer-console-api executes delete_ticket_stock", func(t *testing.T) {
		assert.True(t, canExecute(t, ctx, conn, grantsOrganizerRole, "app.delete_ticket_stock(uuid)"))
		for _, role := range append([]string{grantsZitadelRole, grantsReceptionRole}, grantsReadWriteRoles...) {
			assert.False(t, canExecute(t, ctx, conn, role, "app.delete_ticket_stock(uuid)"), "EXECUTE by %s", role)
		}
	})

	// 20261223150000_create_record_announcements.sql
	t.Run("only the roles that announce execute record_announcements", func(t *testing.T) {
		const function = "app.record_announcements(text, timestamptz, jsonb, text[], text[], text[])"
		announcing := []string{grantsAdminRole, grantsBackendRole, grantsFanRole, grantsOrganizerRole, grantsReceptionRole, grantsWorkerRole}
		for _, role := range append([]string{grantsOrganizerRole, grantsZitadelRole, grantsReceptionRole, grantsRetiredMediaConsumerRole, grantsRetiredSeriesImageConsumerRole, grantsArtistHeroMirrorRole, grantsHumanRole, "app_writer"}, grantsReadWriteRoles...) {
			assert.Equal(t, slices.Contains(announcing, role), canExecute(t, ctx, conn, role, function), "EXECUTE by %s", role)
		}
	})

	// reception-api announces and has no other access to schema dbos: the
	// function lets it record announcements and nothing else.
	t.Run("a role with only EXECUTE records announcements and starts no other workflow", func(t *testing.T) {
		as := func(t *testing.T, sql string, args ...any) error {
			t.Helper()
			tx, err := conn.Begin(ctx)
			require.NoError(t, err)
			defer func() { require.NoError(t, tx.Rollback(ctx)) }()
			_, err = tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{grantsReceptionRole}.Sanitize())
			require.NoError(t, err)
			_, err = tx.Exec(ctx, sql, args...)
			return err
		}
		record := `SELECT app.record_announcements($1, now(), '{}', ARRAY['0192f6a0-0000-7000-8000-0000000000cc'], ARRAY[''], ARRAY[''])`

		assert.NoError(t, as(t, record, "TICKET.admitted"))
		for _, sql := range []string{
			`SELECT dbos.enqueue_workflow(workflow_name => 'refund', queue_name => 'workflows')`,
			`SELECT * FROM dbos.workflow_status`,
			`SELECT * FROM dbos.workflow_input`,
			`INSERT INTO dbos.workflow_status (workflow_uuid, name) VALUES ('x', 'refund')`,
			`UPDATE dbos.workflow_status SET name = 'refund'`,
			`DELETE FROM dbos.workflow_status`,
		} {
			assert.ErrorContains(t, as(t, sql), "permission denied", sql)
		}
	})

	t.Run("reception-api holds only the reception reads and writes", func(t *testing.T) {
		assert.True(t, hasSchemaUsage(t, ctx, conn, grantsReceptionRole))
		for _, table := range tables {
			want := receptionAccess[table]
			assert.Equal(t, want.selects, hasTablePrivilege(t, ctx, conn, grantsReceptionRole, table, "SELECT"), "SELECT on %s", table)
			assert.Equal(t, want.insert, hasTablePrivilege(t, ctx, conn, grantsReceptionRole, table, "INSERT"), "INSERT on %s", table)
			for _, privilege := range []string{"UPDATE", "DELETE", "TRUNCATE", "REFERENCES", "TRIGGER"} {
				assert.False(t, hasTablePrivilege(t, ctx, conn, grantsReceptionRole, table, privilege), "table-level %s on %s", privilege, table)
			}
			for _, column := range listColumns(t, ctx, conn, table) {
				assert.Equal(t, want.selects || slices.Contains(want.selectColumns, column),
					hasColumnPrivilege(t, ctx, conn, grantsReceptionRole, table, column, "SELECT"),
					"SELECT on %s.%s", table, column)
				assert.Equal(t, slices.Contains(want.updateColumns, column),
					hasColumnPrivilege(t, ctx, conn, grantsReceptionRole, table, column, "UPDATE"),
					"UPDATE on %s.%s", table, column)
			}
		}
		assert.False(t, hasAnySequencePrivilege(t, ctx, conn, grantsReceptionRole), "sequence privilege")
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

	// 20261201150000_grant_artist_hero_mirror_app_schema.sql
	t.Run("artist-hero-mirror reads artists and updates only hero_fanart_image_id", func(t *testing.T) {
		role := grantsArtistHeroMirrorRole
		assert.True(t, hasSchemaUsage(t, ctx, conn, role))
		for _, table := range tables {
			assert.Equal(t, table == "artists", hasTablePrivilege(t, ctx, conn, role, table, "SELECT"), "SELECT on %s", table)
			for _, privilege := range []string{"INSERT", "UPDATE", "DELETE", "TRUNCATE", "REFERENCES", "TRIGGER"} {
				assert.False(t, hasTablePrivilege(t, ctx, conn, role, table, privilege), "table-level %s on %s", privilege, table)
			}
			for _, column := range listColumns(t, ctx, conn, table) {
				assert.Equal(t, table == "artists" && column == "hero_fanart_image_id",
					hasColumnPrivilege(t, ctx, conn, role, table, column, "UPDATE"),
					"UPDATE on %s.%s", table, column)
			}
		}
		assert.False(t, hasAnySequencePrivilege(t, ctx, conn, role), "sequence privilege")
		assert.False(t, hasTablePrivilege(t, ctx, conn, role, grantsProbeTable, "SELECT"), "default privileges reach a table created later")
	})

	// The job's own queries run under its role: a column or table the role
	// cannot read fails here, not in production (the other repository tests
	// run as a superuser).
	t.Run("artist-hero-mirror runs the job's repository calls under its role", func(t *testing.T) {
		const artistID = "0192f6a0-0000-7000-8000-0000000000aa"
		_, err := conn.Exec(ctx, `INSERT INTO app.artists (id, name, mbid, fanart)
			VALUES ($1, 'Hero Role', '5b11f448-2d57-455b-8292-629df8357062', '{"artistbackground":[{"id":"10361","url":"https://assets.fanart.tv/a.jpg","likes":"1","lang":""}]}')`, artistID)
		require.NoError(t, err)

		cfg, err := pgxpool.ParseConfig(conn.Config().ConnString())
		require.NoError(t, err)
		cfg.MaxConns = 1
		cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
			_, err := c.Exec(ctx, "SET ROLE "+pgx.Identifier{grantsArtistHeroMirrorRole}.Sanitize())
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

	t.Run("zitadel holds no app privileges", func(t *testing.T) {
		assert.False(t, hasSchemaUsage(t, ctx, conn, grantsZitadelRole), "USAGE on schema app")
		for _, table := range tables {
			for _, privilege := range []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "REFERENCES", "TRIGGER"} {
				assert.False(t, hasTablePrivilege(t, ctx, conn, grantsZitadelRole, table, privilege), "%s on %s", privilege, table)
			}
			// Column privileges exist only for these kinds.
			for _, privilege := range []string{"SELECT", "INSERT", "UPDATE", "REFERENCES"} {
				assert.False(t, hasAnyColumnPrivilege(t, ctx, conn, grantsZitadelRole, table, privilege), "column %s on %s", privilege, table)
			}
		}
		assert.False(t, hasAnySequencePrivilege(t, ctx, conn, grantsZitadelRole), "sequence privilege")
	})

	t.Run("every IAM role reads the musicbrainz copy and only backend-app writes it", func(t *testing.T) {
		table := "musicbrainz.artists"
		hasPrivilege := func(role, privilege string) bool {
			var ok bool
			require.NoError(t, conn.QueryRow(ctx, `SELECT has_table_privilege($1, $2, $3)`, role, table, privilege).Scan(&ok))
			return ok
		}
		for _, role := range []string{grantsOrganizerRole, grantsZitadelRole, grantsReceptionRole, grantsArtistHeroMirrorRole, grantsAdminRole, grantsBackendRole, grantsFanRole, grantsWorkerRole} {
			assert.True(t, hasPrivilege(role, "SELECT"), "SELECT for %s", role)
		}
		for _, privilege := range []string{"INSERT", "UPDATE", "DELETE"} {
			assert.True(t, hasPrivilege(grantsBackendRole, privilege), "%s for backend-app", privilege)
			assert.False(t, hasPrivilege(grantsFanRole, privilege), "%s for fan-api", privilege)
		}
		for _, role := range []string{grantsRetiredMediaConsumerRole, grantsRetiredSeriesImageConsumerRole} {
			assert.False(t, hasPrivilege(role, "SELECT"), "SELECT for the retired %s", role)
		}
	})

	for _, role := range []string{grantsRetiredMediaConsumerRole, grantsRetiredSeriesImageConsumerRole} {
		t.Run("retired "+role+" holds nothing that blocks dropping it", func(t *testing.T) {
			assert.False(t, hasSchemaUsage(t, ctx, conn, role), "USAGE on schema app")
			for _, table := range tables {
				for _, privilege := range []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "REFERENCES", "TRIGGER"} {
					assert.False(t, hasTablePrivilege(t, ctx, conn, role, table, privilege), "%s on %s", privilege, table)
				}
			}
			assert.False(t, hasAnySequencePrivilege(t, ctx, conn, role), "sequence privilege")
			// DROP ROLE fails while pg_shdepend records any privilege, default
			// privilege or ownership of the role in a database.
			var dependents int
			require.NoError(t, conn.QueryRow(ctx, `
			SELECT count(*) FROM pg_shdepend
			WHERE refclassid = 'pg_authid'::regclass
			  AND refobjid = (SELECT oid FROM pg_roles WHERE rolname = $1)
			  AND dbid = (SELECT oid FROM pg_database WHERE datname = current_database())`, role).Scan(&dependents))
			assert.Zero(t, dependents, "objects in the database depend on %s", role)
		})
	}

	t.Run("other service accounts keep full CRUD", func(t *testing.T) {
		for _, role := range grantsReadWriteRoles {
			for _, table := range tables {
				for _, privilege := range []string{"SELECT", "INSERT", "UPDATE", "DELETE"} {
					want := privilege == "SELECT" || table != grantsRevisionTable
					assert.Equal(t, want, hasTablePrivilege(t, ctx, conn, role, table, privilege), "%s: %s on %s", role, privilege, table)
				}
			}
		}
	})

	// 20261223110000_grant_workflow_worker.sql: the worker ran as fan-api until
	// it got its own role, so the two roles hold the same privileges.
	t.Run("workflow-worker holds exactly the privileges of fan-api", func(t *testing.T) {
		fan := listPrivileges(t, ctx, conn, grantsFanRole)
		require.NotEmpty(t, fan)
		assert.Equal(t, fan, listPrivileges(t, ctx, conn, grantsWorkerRole))
	})

	// fan-api and workflow-worker run and start workflows; backend-app (the
	// jobs) and admin-console-api start them
	// (20261031090000_grant_dbos_to_backend_app_and_admin_console_api.sql), and
	// so does organizer-console-api, for the sign-in links email
	// (the migration grant_dbos_to_organizer_console_api).
	t.Run("only fan-api, workflow-worker, backend-app, admin-console-api and organizer-console-api reach the workflow tables in schema dbos", func(t *testing.T) {
		for _, role := range append([]string{grantsOrganizerRole, grantsZitadelRole, grantsReceptionRole, grantsRetiredMediaConsumerRole, grantsRetiredSeriesImageConsumerRole, grantsArtistHeroMirrorRole}, grantsReadWriteRoles...) {
			want := role == grantsFanRole || role == grantsWorkerRole || role == grantsBackendRole || role == grantsAdminRole || role == grantsOrganizerRole
			assert.Equal(t, want, hasSchemaPrivilege(t, ctx, conn, role, "dbos", "USAGE"), "USAGE on schema dbos for %s", role)
			assert.Equal(t, want, hasTablePrivilegeIn(t, ctx, conn, role, "dbos", "workflow_status", "SELECT"), "SELECT on dbos.workflow_status for %s", role)
		}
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
	roles := append([]string{grantsOrganizerRole, grantsZitadelRole, grantsReceptionRole, grantsRetiredMediaConsumerRole, grantsRetiredSeriesImageConsumerRole, grantsArtistHeroMirrorRole, grantsHumanRole}, grantsReadWriteRoles...)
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
	for _, role := range roles {
		if role != grantsWorkerRole {
			createRole(role)
		}
	}
	applyMigrations("--to-version", grantsBeforeWorkerVersion)
	createRole(grantsWorkerRole)
	applyMigrations()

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

func listColumns(t *testing.T, ctx context.Context, conn *pgx.Conn, table string) []string {
	t.Helper()
	rows, err := conn.Query(ctx,
		`SELECT column_name FROM information_schema.columns WHERE table_schema = 'app' AND table_name = $1 ORDER BY ordinal_position`,
		table)
	require.NoError(t, err)
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return columns
}

func hasSchemaUsage(t *testing.T, ctx context.Context, conn *pgx.Conn, role string) bool {
	t.Helper()
	var ok bool
	require.NoError(t, conn.QueryRow(ctx, `SELECT has_schema_privilege($1, 'app', 'USAGE')`, role).Scan(&ok))
	return ok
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

func hasAnyColumnPrivilege(t *testing.T, ctx context.Context, conn *pgx.Conn, role, table, privilege string) bool {
	t.Helper()
	var ok bool
	require.NoError(t, conn.QueryRow(ctx, `SELECT has_any_column_privilege($1, 'app.' || $2, $3)`, role, table, privilege).Scan(&ok))
	return ok
}

func hasColumnPrivilege(t *testing.T, ctx context.Context, conn *pgx.Conn, role, table, column, privilege string) bool {
	t.Helper()
	var ok bool
	require.NoError(t, conn.QueryRow(ctx, `SELECT has_column_privilege($1, 'app.' || $2, $3, $4)`, role, table, column, privilege).Scan(&ok))
	return ok
}

// hasAnySequencePrivilege reports whether role holds any privilege on any
// sequence in schema app, including sequences created after the migrations
// ran (none exist today, so the probe sequence checks the default privileges).
func hasAnySequencePrivilege(t *testing.T, ctx context.Context, conn *pgx.Conn, role string) bool {
	t.Helper()
	_, err := conn.Exec(ctx, `CREATE SEQUENCE IF NOT EXISTS app.grants_probe_seq`)
	require.NoError(t, err)
	var ok bool
	require.NoError(t, conn.QueryRow(ctx, `
		SELECT COALESCE(bool_or(
			has_sequence_privilege($1, 'app.' || sequencename, 'USAGE')
			OR has_sequence_privilege($1, 'app.' || sequencename, 'SELECT')
			OR has_sequence_privilege($1, 'app.' || sequencename, 'UPDATE')), false)
		FROM pg_sequences WHERE schemaname = 'app'`, role).Scan(&ok))
	return ok
}

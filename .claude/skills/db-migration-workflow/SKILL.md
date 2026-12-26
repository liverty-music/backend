---
name: db-migration-workflow
description: Backend Atlas migration workflow - generating, applying and validating migrations locally, how the Atlas Kubernetes Operator applies them in GKE, and the files a new migration PR must touch. Use when adding or changing a database migration in this repository.
---

### Database Migrations

Database migrations are managed by **Atlas** with two distinct workflows:

#### Local Development

```bash
# Generate a new migration from schema changes
scripts/atlas-dev.sh atlas migrate diff --env local <migration_name>

# Apply migrations locally
atlas migrate apply --env local

# Validate migration integrity
scripts/atlas-dev.sh atlas migrate validate --env local
```

`migrate diff` and `migrate validate` replay the migration directory into a dev database. `scripts/atlas-dev.sh` starts a fresh PostgreSQL container with an empty schema `app`, points `ATLAS_DEV_URL` (read by `atlas.hcl`) at it with `search_path=app`, runs the command and removes the container. The replay then puts every table in `app`, as production does, and Atlas writes unqualified names. Each run gets its own container on a port Docker picks, so sessions can run side by side; a container is never reused, because the replay leaves schema `dbos` behind and a second replay in it fails. `migrate apply`, `migrate hash` and `migrate new` need no dev database.

`env "local"` applies with `search_path=app`, as production does, and keeps the revision table in `app.atlas_schema_revisions`. A local database migrated before #769 has its older tables in `public` and its revisions in schema `atlas_schema_revisions`; reset it once (`docker compose down -v`, then `docker compose up -d postgres` and `atlas migrate apply --env local`).

Migration files live in `k8s/atlas/base/migrations/`. The desired-state schema is at `internal/infrastructure/database/rdb/schema/schema.sql`.

#### Production (GKE)

Production migrations are handled by the **Atlas Kubernetes Operator** — the backend application does NOT run migrations at startup.

- **AtlasMigration CRD** + **ConfigMap** are defined in `k8s/atlas/base/`
- ArgoCD syncs from `k8s/atlas/overlays/<env>` via a dedicated `backend-migrations` Application
- The operator connects to Cloud SQL as the `postgres` user (password from K8s Secret synced by ESO)
- All tables reside in the `app` schema (`search_path=app`)
- Sync wave ordering ensures migrations complete before the backend Deployment starts

When adding a new migration:
1. Edit `schema.sql` to the desired state first; never write a schema migration by hand (functions are the exception, see "Function migrations"). Lock-safety rules for the generated SQL (concurrent indexes, `NOT VALID` constraints, expand and contract) are in the `postgres-migration` skill.
2. Generate the file with `scripts/atlas-dev.sh atlas migrate diff --env local <descriptive_name>` (needs Docker for the dev database). An empty diff means no migration is needed. An unexpected `DROP` + `CREATE` pair means `schema.sql` drifted from the migrations; fix `schema.sql` instead of the generated file.
3. To add data changes (a backfill) or `-- atlas:txmode none` (required for `CREATE INDEX CONCURRENTLY`), edit the generated file and run `atlas migrate hash --env local`. The generated file needs no other edit: its names are unqualified and no `SET search_path` is required, because production, the local database, CI's test database and the dev database of `migrate diff` and `migrate validate` all apply migrations with `search_path=app`. Older files start with `SET search_path TO app, public;` from the time the dev database had no search path; leave them as they are.
4. Add the new file to `k8s/atlas/base/kustomization.yaml` under `configMapGenerator.files`.
5. Run `scripts/check-migration-drift.sh` (kustomization listing, `schema.sql` changed with the migrations, `atlas migrate validate` through `scripts/atlas-dev.sh`, timestamp order against `origin/main`) and `make lint-schema`.
6. All of these changes go in the same PR.

#### Reference data (areas and time zones)

The area and time zone rows (`areas`, `time_zones`, `country_time_zones`, `area_memberships`) are not written by schema migrations. `scripts/areas` generates them from pinned CLDR, IANA tzdata and Natural Earth releases into `k8s/atlas/base/reference-data/`, a second migration directory: the seed is too large for the schema migrations' ConfigMap (1 MiB). The `backend-reference-data` AtlasMigration applies it after the schema migrations (sync wave 2), database-scoped, with its history in the schema `atlas_reference_data` and `20261124120000_baseline.sql` as its baseline. The tables themselves stay in `schema.sql` and the schema migrations.

- To change the data, edit the pins or the hand-kept CSV files in `scripts/areas`, run `go run ./scripts/areas -out k8s/atlas/base/reference-data/<version>_seed_areas.sql` (it writes only the rows that changed since `scripts/areas/seed.json`), run `atlas migrate hash --dir file://k8s/atlas/base/reference-data`, and add the file to the `atlas-reference-data-dir` ConfigMap in `k8s/atlas/base/kustomization.yaml`.
- A schema migration that depends on new reference rows (a foreign key to a new code) goes in a later merge: both directories apply in the same sync, schema first.
- `testutil.NewDatabase`, CI and `scripts/check-migration-drift.sh` cover the directory too.

#### Function migrations

Atlas Community (the CLI without `atlas login`, which this repository uses) cannot read functions, procedures, triggers or views from the desired state: a `CREATE FUNCTION` in `schema.sql` makes `migrate diff` fail with `functions and procedures are available to logged-in users only`. It also skips them when it inspects a database, so a diff never drops one. Keep them out of `schema.sql`:

- Write the function by hand in a migration (`atlas migrate new <name>`, then `atlas migrate hash --env local`), with its `COMMENT ON FUNCTION` and grants. A change to it is a new migration with `CREATE OR REPLACE FUNCTION`.
- Leave a comment in `schema.sql` where the function would be, naming the latest migration that defines it (cf. `delete_ticket_stock`).
- A migration can hold both: generate the schema part with `migrate diff`, then append the function by hand and rehash.

#### Grant migrations (Cloud SQL IAM users)

Privileges are not part of `schema.sql`, so grant migrations are written by hand (`atlas migrate new <name>`, then `atlas migrate hash`). Rules:

- Grant a new workload's IAM user by its own name pattern (e.g. `rolname LIKE 'fan-api@%.iam'`), never with a generic `rolname LIKE '%@%.iam'` loop.
- If a generic loop is unavoidable, it MUST exclude the narrow-privilege roles: `AND rolname NOT LIKE 'organizer-console-api@%' AND rolname NOT LIKE 'zitadel@%'`. `ALTER DEFAULT PRIVILEGES` in such a loop reaches every table created later, because migrations run as `postgres`.
- Every process has a role of its own (`fan_api`, `workflow_worker`, `venue_coordinates_refresh`, ...; `20261226094609_create_process_roles.sql`). When the code of a process starts or stops using a table, column or function, add the grant or revoke to its role in a new migration. `internal/testutil/dbprivilege` works out what each process needs from the code and fails with the statement to paste; no list is kept by hand. A table gets no default privilege, and a new job under `cmd/job` needs its role in a migration first.
- A privilege a running release still uses stays until the next release: list it in `waiting` of `internal/testutil/dbprivilege/backend_test.go`.
- Until OpenSpec change `grant-each-process-only-what-it-uses` has revoked the privileges granted to the service accounts' users directly (its task 5.1), grant a new use to the process's IAM user too (rule above), so the running release has it.

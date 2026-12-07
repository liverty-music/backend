-- app_writer: the role a person assumes to change data in schema app.
--
-- A person reaches prod through the db-proxy Pod as their own Cloud SQL IAM
-- user, which only reads (20261205081444). Writing needed the built-in
-- `postgres` user: a shared static password, with DDL and role management far
-- beyond a data fix, and sessions that do not name the person. app_writer
-- holds the data privileges of app only (no DDL), cannot log in, and is
-- granted to each human user WITHOUT inheritance: nothing is writable until
-- the session runs `SET ROLE app_writer`, and the session keeps naming the
-- person (session_user). Schema dbos is left out: workflow records are changed
-- through the worker's `workflow` subcommands.
--
-- Atlas keeps its migration history in app.atlas_schema_revisions, so the
-- grants on all tables of app reach it, for app_writer here and for the
-- workload roles since their own migrations. Changing it makes the Atlas
-- Operator run an applied migration again or skip one, which no data fix and
-- no workload needs: only its owner, postgres, may write it.
--
-- Roles belong to the whole server, so the creation tolerates a role that
-- another database's migration created, also concurrently. A human user added
-- later is granted by running the membership statement once as postgres
-- (cloud-provisioning docs/runbooks/cloud-sql-access.md carries it).
DO $$
DECLARE
  human_role TEXT;
  iam_role TEXT;
BEGIN
  BEGIN
    CREATE ROLE app_writer NOLOGIN;
  EXCEPTION WHEN duplicate_object OR unique_violation THEN
    NULL;
  END;

  GRANT USAGE ON SCHEMA app TO app_writer;
  GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA app TO app_writer;
  GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA app TO app_writer;
  ALTER DEFAULT PRIVILEGES IN SCHEMA app GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO app_writer;
  ALTER DEFAULT PRIVILEGES IN SCHEMA app GRANT USAGE, SELECT ON SEQUENCES TO app_writer;

  -- The table exists wherever Atlas applies this file with search_path=app.
  IF to_regclass('app.atlas_schema_revisions') IS NOT NULL THEN
    REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON app.atlas_schema_revisions FROM app_writer;
    FOR iam_role IN SELECT rolname FROM pg_roles WHERE rolname LIKE '%@%' LOOP
      EXECUTE format('REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON app.atlas_schema_revisions FROM %I', iam_role);
    END LOOP;
  END IF;

  FOR human_role IN
    SELECT rolname FROM pg_roles
    WHERE rolname LIKE '%@%' AND rolname NOT LIKE '%.iam'
  LOOP
    EXECUTE format('GRANT app_writer TO %I WITH INHERIT FALSE, SET TRUE', human_role);
  END LOOP;
END
$$;

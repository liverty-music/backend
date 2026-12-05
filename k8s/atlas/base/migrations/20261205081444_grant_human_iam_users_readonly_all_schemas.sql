-- Give human Cloud SQL IAM users the same read-only access to every schema of
-- the database: app, dbos and musicbrainz.
--
-- A person reaches prod through the db-proxy Pod and logs in as their own
-- CLOUD_IAM_USER (cloud-provisioning docs/runbooks/cloud-sql-access.md). They
-- could read app (20261006020000_grant_human_iam_users_readonly_app_schema.sql)
-- and musicbrainz (20261202120100_grant_musicbrainz_catalog_copy.sql) but not
-- dbos, which only the workload roles were granted
-- (20261027120000_create_dbos_schema.sql,
-- 20261031090000_grant_dbos_to_backend_app_and_admin_console_api.sql). Reading
-- a workflow's runs and steps then needed `kubectl exec` into the worker Pod,
-- a write-capable path, for what is a read.
--
-- The loop matches human users only: Cloud SQL names IAM service-account users
-- `<name>@<project>.iam`, so they are excluded and keep their own grants. It
-- covers existing objects and, through ALTER DEFAULT PRIVILEGES, the objects
-- later migrations create (they run as postgres, the owner of every object
-- here). Idempotent: re-granting is a no-op. A human user added later is
-- granted by running the same block once as postgres (the runbook carries it).
DO $$
DECLARE
  human_role TEXT;
  schema_name TEXT;
BEGIN
  FOR human_role IN
    SELECT rolname FROM pg_roles
    WHERE rolname LIKE '%@%' AND rolname NOT LIKE '%.iam'
  LOOP
    FOREACH schema_name IN ARRAY ARRAY['app', 'dbos', 'musicbrainz'] LOOP
      EXECUTE format('GRANT USAGE ON SCHEMA %I TO %I', schema_name, human_role);
      EXECUTE format('GRANT SELECT ON ALL TABLES IN SCHEMA %I TO %I', schema_name, human_role);
      EXECUTE format('GRANT SELECT ON ALL SEQUENCES IN SCHEMA %I TO %I', schema_name, human_role);
      EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA %I GRANT SELECT ON TABLES TO %I', schema_name, human_role);
      EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA %I GRANT SELECT ON SEQUENCES TO %I', schema_name, human_role);
    END LOOP;
  END LOOP;
END
$$;

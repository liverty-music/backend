-- OpenSpec change deliver-events-through-dbos, design decision 5: the workflow
-- worker gets its own database role, `workflow-worker`, instead of `fan-api`.
-- The worker needs both image buckets, and on the shared account that grant
-- would also reach the API that faces the internet.
--
-- Pulumi creates `workflow-worker@<project>.iam` before this migration is
-- merged; the loop skips a role that does not exist, and nothing grants it
-- afterwards. The role was created after every earlier grant loop had run, so
-- it holds nothing yet. It gets exactly what `fan-api` holds, because the
-- worker runs as `fan-api` until its Deployment switches; narrowing both is
-- left to the least-privilege change:
--
--   - app: read and write every table but the migration history
--     (20260817010000_grant_fan_api_app_schema.sql,
--     20261205094039_create_app_writer_role.sql);
--   - dbos: the grants of `dbos migrate --print-user-role`
--     (20261027120000_create_dbos_schema.sql);
--   - musicbrainz: read (20261202120100_grant_musicbrainz_catalog_copy.sql).
DO $$
DECLARE
  iam_role TEXT;
BEGIN
  FOR iam_role IN SELECT rolname FROM pg_roles WHERE rolname LIKE 'workflow-worker@%.iam' LOOP
    EXECUTE format('GRANT USAGE ON SCHEMA app TO %I', iam_role);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA app TO %I', iam_role);
    EXECUTE format('GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA app TO %I', iam_role);
    EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA app GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO %I', iam_role);
    EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA app GRANT USAGE, SELECT ON SEQUENCES TO %I', iam_role);
    -- The table exists wherever Atlas applies this file with search_path=app.
    IF to_regclass('app.atlas_schema_revisions') IS NOT NULL THEN
      EXECUTE format('REVOKE INSERT, UPDATE, DELETE ON app.atlas_schema_revisions FROM %I', iam_role);
    END IF;

    EXECUTE format('GRANT USAGE ON SCHEMA "dbos" TO %I', iam_role);
    EXECUTE format('GRANT ALL PRIVILEGES ON ALL TABLES IN SCHEMA "dbos" TO %I', iam_role);
    EXECUTE format('GRANT ALL PRIVILEGES ON ALL SEQUENCES IN SCHEMA "dbos" TO %I', iam_role);
    EXECUTE format('GRANT EXECUTE ON ALL FUNCTIONS IN SCHEMA "dbos" TO %I', iam_role);
    EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA "dbos" GRANT ALL ON TABLES TO %I', iam_role);
    EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA "dbos" GRANT ALL ON SEQUENCES TO %I', iam_role);
    EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA "dbos" GRANT EXECUTE ON FUNCTIONS TO %I', iam_role);

    EXECUTE format('GRANT USAGE ON SCHEMA musicbrainz TO %I', iam_role);
    EXECUTE format('GRANT SELECT ON ALL TABLES IN SCHEMA musicbrainz TO %I', iam_role);
    EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA musicbrainz GRANT SELECT ON TABLES TO %I', iam_role);
  END LOOP;
END
$$;

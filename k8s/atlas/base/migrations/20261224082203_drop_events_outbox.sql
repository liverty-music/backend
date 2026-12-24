-- Remove the last parts of the event delivery over NATS (OpenSpec change
-- deliver-events-through-dbos, task 7.3).
--
-- The outbox held announcements for the forwarder. Since v1.194.0 every
-- announcement is recorded as a workflow (20261223150000_create_record_announcements.sql),
-- and the release before this migration has no code that reads or writes the
-- table. It fails when a row is left, so that no announcement is lost.
DO $$
BEGIN
  IF EXISTS (SELECT FROM watermill_events_outbox) THEN
    RAISE EXCEPTION 'watermill_events_outbox still holds announcements';
  END IF;
END
$$;

-- Drop "watermill_events_outbox" table
DROP TABLE "watermill_events_outbox";

-- Revoke every privilege of the retired series-image-consumer IAM user, whose
-- Deployment is gone: the workflow worker processes series images. PostgreSQL
-- refuses to drop a role that still holds privileges. It holds those of
-- 20261012230000_grant_series_image_consumer_app_schema.sql and, like every IAM
-- service account of that time, those of
-- 20261202120100_grant_musicbrainz_catalog_copy.sql.
--
-- ALTER DEFAULT PRIVILEGES without FOR ROLE changes the defaults of the role
-- that runs this migration, which also ran those two. Revoking a privilege that
-- is not held does nothing, and the loop skips a role that does not exist.
DO $$
DECLARE
  iam_role TEXT;
  schema_name TEXT;
BEGIN
  FOR iam_role IN SELECT rolname FROM pg_roles WHERE rolname LIKE 'series-image-consumer@%.iam' LOOP
    FOREACH schema_name IN ARRAY ARRAY['app', 'musicbrainz'] LOOP
      EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA %I FROM %I', schema_name, iam_role);
      EXECUTE format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA %I FROM %I', schema_name, iam_role);
      EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA %I REVOKE ALL ON TABLES FROM %I', schema_name, iam_role);
      EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA %I REVOKE ALL ON SEQUENCES FROM %I', schema_name, iam_role);
      EXECUTE format('REVOKE ALL ON SCHEMA %I FROM %I', schema_name, iam_role);
    END LOOP;
  END LOOP;
END
$$;

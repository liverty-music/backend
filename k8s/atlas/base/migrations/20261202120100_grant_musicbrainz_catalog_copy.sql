-- OpenSpec change mirror-musicbrainz-catalog (design D1 and D5): who reads and
-- who writes the copy of the MusicBrainz catalog in schema `musicbrainz`.
--
-- Every IAM-authenticated role (service accounts and human users, as in
-- 20260223120000_grant_iam_users_app_schema.sql) except the retired
-- `media-consumer`, which must stay free of grants so Cloud SQL can drop it
-- (20261012235000_revoke_media_consumer_app_schema.sql), reads it, so a person can
-- browse the copy in Cloud SQL Studio and any API can answer from it. The
-- musicbrainz-import job runs as `backend-app` and is the only writer. The
-- default privileges give both to the tables a later migration adds to the
-- schema. A role Pulumi creates after this migration has applied gets nothing
-- here (cf. 20261201150000_grant_artist_hero_mirror_app_schema.sql).
DO $$
DECLARE
  iam_role TEXT;
BEGIN
  FOR iam_role IN SELECT rolname FROM pg_roles
                  WHERE rolname LIKE '%@%' AND rolname NOT LIKE 'media-consumer@%' LOOP
    EXECUTE format('GRANT USAGE ON SCHEMA musicbrainz TO %I', iam_role);
    EXECUTE format('GRANT SELECT ON ALL TABLES IN SCHEMA musicbrainz TO %I', iam_role);
    EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA musicbrainz GRANT SELECT ON TABLES TO %I', iam_role);
  END LOOP;

  FOR iam_role IN SELECT rolname FROM pg_roles WHERE rolname LIKE 'backend-app@%.iam' LOOP
    EXECUTE format('GRANT INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA musicbrainz TO %I', iam_role);
    EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA musicbrainz GRANT INSERT, UPDATE, DELETE ON TABLES TO %I', iam_role);
  END LOOP;
END
$$;

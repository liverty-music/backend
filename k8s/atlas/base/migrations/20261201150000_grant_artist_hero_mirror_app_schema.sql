-- Grant app-schema privileges to the `artist-hero-mirror` Cloud SQL IAM
-- service-account user.
--
-- The artist-hero-mirror CronJob copies each artist's best background image
-- into the served bucket and records the catalog image id it used in
-- artists.hero_fanart_image_id. It runs under its own GSA and authenticates to
-- Cloud SQL as `artist-hero-mirror@<project>.iam` (created by Pulumi in
-- postgres.ts before this migration applies; if the role does not exist yet,
-- the loop below finds nothing, the migration is still recorded as applied,
-- and the grant never happens, so the production `pulumi up` comes first).
--
-- It needs to read artists (the list of candidates with their fanart and hero
-- id) and to write one column, so it gets exactly that: USAGE on the schema,
-- SELECT on artists, and UPDATE on artists.hero_fanart_image_id. No default
-- privileges: a table created later stays out of its reach.
--
-- Earlier grant loops over every `%@%.iam` role (20250726000000,
-- 20260901000000) gave full CRUD on schema app, and default privileges for
-- later tables, to any role that existed when they ran. In production this
-- role is created after them, but a database rebuilt with the role present
-- would hold those grants, so the loop first revokes everything and then
-- grants the set above (cf. the zitadel part of
-- 20261008020000_restrict_organizer_console_api_and_zitadel_app_grants.sql).
DO $$
DECLARE
  iam_role TEXT;
BEGIN
  FOR iam_role IN SELECT rolname FROM pg_roles WHERE rolname LIKE 'artist-hero-mirror@%.iam' LOOP
    EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA app FROM %I', iam_role);
    EXECUTE format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA app FROM %I', iam_role);
    EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA app REVOKE ALL ON TABLES FROM %I', iam_role);
    EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA app REVOKE ALL ON SEQUENCES FROM %I', iam_role);
    EXECUTE format('GRANT USAGE ON SCHEMA app TO %I', iam_role);
    EXECUTE format('GRANT SELECT ON app.artists TO %I', iam_role);
    EXECUTE format('GRANT UPDATE (hero_fanart_image_id) ON app.artists TO %I', iam_role);
  END LOOP;
END
$$;

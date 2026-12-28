-- OpenSpec change keep-similar-artists-in-own-db, design decision 6: the role
-- of the listenbrainz-import job, which replaces the similar artists. Nobody is
-- a member yet; cloud-provisioning assigns the job's database user the role.
--
-- Roles belong to the whole server, so the creation tolerates a role that
-- another database's migration created, also concurrently.
DO $$
BEGIN
  CREATE ROLE listenbrainz_import NOLOGIN;
EXCEPTION WHEN duplicate_object OR unique_violation THEN
  NULL;
END
$$;

GRANT USAGE ON SCHEMA app TO listenbrainz_import;
GRANT INSERT, DELETE ON app.artist_similar_mbids TO listenbrainz_import;
GRANT SELECT, INSERT, UPDATE (dump_id, listener_count) ON app.listening_dump_state TO listenbrainz_import;

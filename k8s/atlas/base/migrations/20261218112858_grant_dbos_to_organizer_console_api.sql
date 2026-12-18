-- send-sign-in-links (apply-workflow-effects-once, task 4.3): the organizer
-- console API starts the workflow that emails the sign-in links, one for every
-- accepted OrganizerService.SendSignInLinks request, instead of sending them
-- from a goroutine that a stop loses. Its role, `organizer-console-api`, gets
-- the grants of `dbos migrate --print-user-role`, by its own name, as
-- 20261031090000_grant_dbos_to_backend_app_and_admin_console_api.sql gives
-- them to `backend-app` and `admin-console-api`. The reception API starts none
-- and still gets nothing.
DO $$
DECLARE
  iam_role TEXT;
BEGIN
  FOR iam_role IN SELECT rolname FROM pg_roles
                  WHERE rolname LIKE 'organizer-console-api@%.iam' LOOP
    EXECUTE format('GRANT USAGE ON SCHEMA "dbos" TO %I', iam_role);
    EXECUTE format('GRANT ALL PRIVILEGES ON ALL TABLES IN SCHEMA "dbos" TO %I', iam_role);
    EXECUTE format('GRANT ALL PRIVILEGES ON ALL SEQUENCES IN SCHEMA "dbos" TO %I', iam_role);
    EXECUTE format('GRANT EXECUTE ON ALL FUNCTIONS IN SCHEMA "dbos" TO %I', iam_role);
    EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA "dbos" GRANT ALL ON TABLES TO %I', iam_role);
    EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA "dbos" GRANT ALL ON SEQUENCES TO %I', iam_role);
    EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA "dbos" GRANT EXECUTE ON FUNCTIONS TO %I', iam_role);
  END LOOP;
END
$$;

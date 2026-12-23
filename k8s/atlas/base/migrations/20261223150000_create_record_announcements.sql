-- OpenSpec change deliver-events-through-dbos, design decisions 1 and 2: a
-- repository method announces a change by recording one `deliver-announcement`
-- workflow for each announcement in the transaction of the change. The workflow
-- worker starts the receivers.
--
-- The function is the only way to do so. It runs with the rights of its owner,
-- because the announcing roles must not write schema `dbos`: whoever may write
-- there can start any workflow, refunds included. Everything that decides what
-- runs (the workflow, its queue, the prefix of its id, its deadline of 7 days
-- and the application) is fixed here, so a caller can only record announcements.
-- The Go side of these names is in internal/usecase/announcement_delivery.go
-- and internal/infrastructure/workflow/workflow.go; a test compares them.
--
-- The names are qualified and search_path is fixed, so a caller cannot make the
-- function call an object of its own.
CREATE FUNCTION app.record_announcements(
  subject text,
  announce_time timestamptz,
  trace jsonb,
  ids text[],
  abouts text[],
  payloads text[]
) RETURNS bigint
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
  SELECT count(dbos.enqueue_workflow(
    workflow_name => 'deliver-announcement',
    queue_name => 'announcements',
    positional_args => ARRAY[json_build_object(
      'id', a.id,
      'subject', subject,
      'time', announce_time,
      'about', a.about,
      'trace', trace,
      'position', a.position,
      'payload', a.payload
    )],
    config_name => 'deliver-announcement',
    workflow_id => 'deliver-announcement:' || a.id,
    app_version => '1',
    timeout_ms => 604800000,
    priority => a.position::int,
    application_name => 'liverty-music-backend'
  ))
  FROM unnest(ids, abouts, payloads) WITH ORDINALITY AS a(id, about, payload, position)
$$;

COMMENT ON FUNCTION app.record_announcements(text, timestamptz, jsonb, text[], text[], text[]) IS
  'Records one deliver-announcement workflow for each announcement of one list, in the transaction of the change it announces, and returns how many. ids, abouts (empty when the payload names what it is about) and payloads (base64 of the binary protobuf) are parallel. The position in the list is the priority, so an announcement made alone does not wait behind a long list.';

REVOKE ALL ON FUNCTION app.record_announcements(text, timestamptz, jsonb, text[], text[], text[]) FROM PUBLIC;

-- The roles of the workloads that announce. identity has no database role, and
-- artist-hero-mirror, series-image-consumer and zitadel announce nothing.
DO $$
DECLARE
  iam_role TEXT;
BEGIN
  FOR iam_role IN
    SELECT rolname FROM pg_roles
    WHERE rolname LIKE 'admin-console-api@%.iam'
       OR rolname LIKE 'backend-app@%.iam'
       OR rolname LIKE 'fan-api@%.iam'
       OR rolname LIKE 'organizer-console-api@%.iam'
       OR rolname LIKE 'reception-api@%.iam'
       OR rolname LIKE 'workflow-worker@%.iam'
  LOOP
    EXECUTE format('GRANT EXECUTE ON FUNCTION app.record_announcements(text, timestamptz, jsonb, text[], text[], text[]) TO %I', iam_role);
  END LOOP;
END
$$;

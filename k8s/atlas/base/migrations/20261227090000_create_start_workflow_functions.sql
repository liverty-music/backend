-- OpenSpec change grant-each-process-only-what-it-uses, design decision 3: an
-- API server or a job starts a workflow through a function of that workflow and
-- reads its result through app.read_workflow_result, so that its database role
-- needs no right on the records of the workflow engine. EXECUTE on the function
-- of a workflow is the right to start it and to read its result.
--
-- The start functions run with the rights of their owner. Which workflow, which
-- application and which version run is fixed here; search_path is fixed and the
-- names are qualified, so a caller cannot make a function call an object of its
-- own. The Go side is internal/infrastructure/workflow/process_client.go.

-- What the start functions share. No process may execute it: it takes the name
-- of the workflow.
CREATE FUNCTION app.enqueue_process_workflow(
  p_workflow text,
  p_id text,
  p_input json,
  p_queue text,
  p_timeout_ms bigint,
  p_delay_ms bigint,
  p_priority integer,
  p_partition_key text,
  p_attributes jsonb
) RETURNS void
LANGUAGE plpgsql
SET search_path = pg_catalog, pg_temp
AS $$
DECLARE
  is_new boolean;
  stored_name text;
BEGIN
  IF p_id IS NULL OR p_id = '' THEN
    RAISE EXCEPTION 'a workflow needs an id' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  IF p_timeout_ms IS NULL OR p_timeout_ms <= 0 THEN
    RAISE EXCEPTION 'a workflow needs a deadline' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  is_new := NOT EXISTS (SELECT 1 FROM dbos.workflow_status s WHERE s.workflow_uuid = p_id);
  PERFORM dbos.enqueue_workflow(
    workflow_name => p_workflow,
    queue_name => p_queue,
    positional_args => ARRAY[p_input],
    config_name => p_workflow,
    workflow_id => p_id,
    app_version => '1',
    timeout_ms => p_timeout_ms,
    priority => p_priority,
    queue_partition_key => p_partition_key,
    delay_until_epoch_ms => CASE WHEN p_delay_ms > 0
      THEN (extract(epoch FROM clock_timestamp()) * 1000)::bigint + p_delay_ms END,
    application_name => 'liverty-music-backend'
  );
  -- An id that exists starts nothing. One of another workflow is refused, as
  -- DBOS refuses it.
  SELECT s.name INTO stored_name FROM dbos.workflow_status s WHERE s.workflow_uuid = p_id;
  IF stored_name <> p_workflow THEN
    RAISE EXCEPTION 'workflow id % belongs to another workflow', p_id USING ERRCODE = 'unique_violation';
  END IF;
  -- enqueue_workflow takes no attributes, which carry the trace of the start.
  IF is_new AND p_attributes IS NOT NULL THEN
    UPDATE dbos.workflow_status SET attributes = p_attributes WHERE workflow_uuid = p_id;
  END IF;
END
$$;

COMMENT ON FUNCTION app.enqueue_process_workflow(text, text, json, text, bigint, bigint, integer, text, jsonb) IS
  'What the app.start_<workflow> functions share.';
REVOKE ALL ON FUNCTION app.enqueue_process_workflow(text, text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

CREATE FUNCTION app.start_change_follow_plan(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('change-follow-plan', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_change_follow_plan(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow change-follow-plan once per id.';
REVOKE ALL ON FUNCTION app.start_change_follow_plan(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

CREATE FUNCTION app.start_confirm_lottery_entry(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('confirm-lottery-entry', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_confirm_lottery_entry(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow confirm-lottery-entry once per id.';
REVOKE ALL ON FUNCTION app.start_confirm_lottery_entry(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

CREATE FUNCTION app.start_confirm_resale_entry(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('confirm-resale-entry', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_confirm_resale_entry(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow confirm-resale-entry once per id.';
REVOKE ALL ON FUNCTION app.start_confirm_resale_entry(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

CREATE FUNCTION app.start_delete_organizer(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('delete-organizer', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_delete_organizer(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow delete-organizer once per id.';
REVOKE ALL ON FUNCTION app.start_delete_organizer(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

CREATE FUNCTION app.start_delete_user(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('delete-user', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_delete_user(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow delete-user once per id.';
REVOKE ALL ON FUNCTION app.start_delete_user(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

CREATE FUNCTION app.start_deliver_notification(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('deliver-notification', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_deliver_notification(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow deliver-notification once per id.';
REVOKE ALL ON FUNCTION app.start_deliver_notification(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

CREATE FUNCTION app.start_deliver_reminder(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('deliver-reminder', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_deliver_reminder(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow deliver-reminder once per id.';
REVOKE ALL ON FUNCTION app.start_deliver_reminder(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

CREATE FUNCTION app.start_issue(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('issue', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_issue(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow issue once per id.';
REVOKE ALL ON FUNCTION app.start_issue(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

CREATE FUNCTION app.start_record_passkey_change(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('record-passkey-change', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_record_passkey_change(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow record-passkey-change once per id.';
REVOKE ALL ON FUNCTION app.start_record_passkey_change(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

CREATE FUNCTION app.start_refund_order(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('refund-order', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_refund_order(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow refund-order once per id.';
REVOKE ALL ON FUNCTION app.start_refund_order(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

CREATE FUNCTION app.start_reissue_email_verification(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('reissue-email-verification', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_reissue_email_verification(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow reissue-email-verification once per id.';
REVOKE ALL ON FUNCTION app.start_reissue_email_verification(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

CREATE FUNCTION app.start_respond_dispute(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('respond-dispute', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_respond_dispute(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow respond-dispute once per id.';
REVOKE ALL ON FUNCTION app.start_respond_dispute(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

CREATE FUNCTION app.start_search_concerts(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('search-concerts', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_search_concerts(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow search-concerts once per id.';
REVOKE ALL ON FUNCTION app.start_search_concerts(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

CREATE FUNCTION app.start_send_passkey_recovery_link(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('send-passkey-recovery-link', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_send_passkey_recovery_link(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow send-passkey-recovery-link once per id.';
REVOKE ALL ON FUNCTION app.start_send_passkey_recovery_link(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

CREATE FUNCTION app.start_send_sign_in_links(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('send-sign-in-links', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_send_sign_in_links(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow send-sign-in-links once per id.';
REVOKE ALL ON FUNCTION app.start_send_sign_in_links(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

CREATE FUNCTION app.start_settle_dispute(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('settle-dispute', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_settle_dispute(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow settle-dispute once per id.';
REVOKE ALL ON FUNCTION app.start_settle_dispute(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

CREATE FUNCTION app.start_sync_follow_plan(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('sync-follow-plan', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_sync_follow_plan(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow sync-follow-plan once per id.';
REVOKE ALL ON FUNCTION app.start_sync_follow_plan(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

-- A workflow the caller may not start does not exist for it. session_user is the
-- process's login, which holds what its role holds.
CREATE FUNCTION app.read_workflow_result(p_id text)
RETURNS TABLE (status text, output text, error text, serialization text)
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
  SELECT w.status, coalesce(o.output, w.output), coalesce(o.error, w.error), w.serialization
  FROM dbos.workflow_status w
  LEFT JOIN dbos.workflow_output o ON o.workflow_uuid = w.workflow_uuid
  WHERE w.workflow_uuid = p_id
    AND EXISTS (
      SELECT 1
      FROM pg_proc p
      JOIN pg_namespace n ON n.oid = p.pronamespace
      WHERE n.nspname = 'app'
        AND p.proname = 'start_' || replace(w.name, '-', '_')
        AND has_function_privilege(session_user, p.oid, 'EXECUTE')
    )
$$;
COMMENT ON FUNCTION app.read_workflow_result(text) IS
  'The state and stored outcome of a workflow the caller may start; no row otherwise.';
REVOKE ALL ON FUNCTION app.read_workflow_result(text) FROM PUBLIC;

GRANT EXECUTE ON FUNCTION app.start_change_follow_plan(text, json, text, bigint, bigint, integer, text, jsonb) TO fan_api;
GRANT EXECUTE ON FUNCTION app.start_confirm_lottery_entry(text, json, text, bigint, bigint, integer, text, jsonb) TO fan_api;
GRANT EXECUTE ON FUNCTION app.start_confirm_resale_entry(text, json, text, bigint, bigint, integer, text, jsonb) TO fan_api;
GRANT EXECUTE ON FUNCTION app.start_delete_user(text, json, text, bigint, bigint, integer, text, jsonb) TO fan_api;
GRANT EXECUTE ON FUNCTION app.start_issue(text, json, text, bigint, bigint, integer, text, jsonb) TO fan_api;
GRANT EXECUTE ON FUNCTION app.start_record_passkey_change(text, json, text, bigint, bigint, integer, text, jsonb) TO fan_api;
GRANT EXECUTE ON FUNCTION app.start_reissue_email_verification(text, json, text, bigint, bigint, integer, text, jsonb) TO fan_api;
GRANT EXECUTE ON FUNCTION app.start_respond_dispute(text, json, text, bigint, bigint, integer, text, jsonb) TO fan_api;
GRANT EXECUTE ON FUNCTION app.start_send_passkey_recovery_link(text, json, text, bigint, bigint, integer, text, jsonb) TO fan_api;
GRANT EXECUTE ON FUNCTION app.start_settle_dispute(text, json, text, bigint, bigint, integer, text, jsonb) TO fan_api;
GRANT EXECUTE ON FUNCTION app.start_sync_follow_plan(text, json, text, bigint, bigint, integer, text, jsonb) TO fan_api;

GRANT EXECUTE ON FUNCTION app.start_delete_organizer(text, json, text, bigint, bigint, integer, text, jsonb) TO admin_console_api;
GRANT EXECUTE ON FUNCTION app.start_delete_user(text, json, text, bigint, bigint, integer, text, jsonb) TO admin_console_api;
GRANT EXECUTE ON FUNCTION app.start_deliver_notification(text, json, text, bigint, bigint, integer, text, jsonb) TO admin_console_api;
GRANT EXECUTE ON FUNCTION app.start_refund_order(text, json, text, bigint, bigint, integer, text, jsonb) TO admin_console_api;

GRANT EXECUTE ON FUNCTION app.start_send_sign_in_links(text, json, text, bigint, bigint, integer, text, jsonb) TO organizer_console_api;

GRANT EXECUTE ON FUNCTION app.start_search_concerts(text, json, text, bigint, bigint, integer, text, jsonb) TO concert_discovery;

GRANT EXECUTE ON FUNCTION app.start_deliver_reminder(text, json, text, bigint, bigint, integer, text, jsonb) TO sales_reminders;
GRANT EXECUTE ON FUNCTION app.read_workflow_result(text) TO fan_api;
GRANT EXECUTE ON FUNCTION app.read_workflow_result(text) TO admin_console_api;

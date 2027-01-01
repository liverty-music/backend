-- OpenSpec change limit-what-one-caller-can-cause, design decision 6: Subscribe
-- starts a paid plan in the workflow start-follow-plan instead of calling the
-- payment provider under a lock, so the fan API needs the function that starts
-- that workflow (see 20261227090000_create_start_workflow_functions.sql).
SET LOCAL lock_timeout = '5s';

CREATE FUNCTION app.start_start_follow_plan(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('start-follow-plan', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_start_follow_plan(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow start-follow-plan once per id.';
REVOKE ALL ON FUNCTION app.start_start_follow_plan(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.start_start_follow_plan(text, json, text, bigint, bigint, integer, text, jsonb) TO fan_api;

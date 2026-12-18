-- atlas:txmode none

-- The DBOS system table changes of DBOS Transact v1.11.0 (OpenSpec change
-- apply-workflow-effects-once). No transaction: the DBOS SQL builds indexes
-- with CREATE INDEX CONCURRENTLY, which Postgres refuses inside a transaction
-- block. Edit the block between the markers only by pasting the output of
-- `dbos migrate --print-migrations 131` again.

-- BEGIN dbos migrate --print-migrations 131
-- Migration 131
-- Migration 131: Objects stored with DBOS.store_external_object, so garbage
-- collection can find those whose owner is gone.

CREATE TABLE IF NOT EXISTS "dbos"."external_objects" (
    "object_key" TEXT NOT NULL,
    "store_id" TEXT NOT NULL,
    "workflow_uuid" TEXT NOT NULL,
    "created_at" BIGINT NOT NULL,
    PRIMARY KEY ("store_id", "object_key")
);

CREATE INDEX IF NOT EXISTS "idx_external_objects_store_created_at" ON "dbos"."external_objects" ("store_id", "created_at");
UPDATE "dbos".dbos_migrations SET version = 131;
-- Migration 132
-- Migration 132: Queue position is read after any row lock the enqueuing
-- transaction waited on, so it follows lock order.

CREATE OR REPLACE FUNCTION "dbos".enqueue_workflow(
    workflow_name TEXT,
    queue_name TEXT,
    positional_args JSON[] DEFAULT ARRAY[]::JSON[],
    named_args JSON DEFAULT '{}'::JSON,
    class_name TEXT DEFAULT NULL,
    config_name TEXT DEFAULT NULL,
    workflow_id TEXT DEFAULT NULL,
    app_version TEXT DEFAULT NULL,
    timeout_ms BIGINT DEFAULT NULL,
    deadline_epoch_ms BIGINT DEFAULT NULL,
    deduplication_id TEXT DEFAULT NULL,
    priority INT4 DEFAULT NULL,
    queue_partition_key TEXT DEFAULT NULL,
    authenticated_user TEXT DEFAULT NULL,
    authenticated_roles TEXT DEFAULT NULL,
    delay_until_epoch_ms BIGINT DEFAULT NULL,
    application_name TEXT DEFAULT NULL
) RETURNS TEXT AS $$
DECLARE
    v_workflow_id TEXT;
    v_serialized_inputs TEXT;
    v_owner_xid TEXT;
    v_recovery_attempts INT4 := 0;
    v_priority INT4;
    v_status TEXT;
BEGIN

    -- Validate required parameters
    IF workflow_name IS NULL OR workflow_name = '' THEN
        RAISE EXCEPTION 'Workflow name cannot be null or empty';
    END IF;
    IF queue_name IS NULL OR queue_name = '' THEN
        RAISE EXCEPTION 'Queue name cannot be null or empty';
    END IF;
    IF named_args IS NOT NULL AND jsonb_typeof(named_args::jsonb) != 'object' THEN
        RAISE EXCEPTION 'Named args must be a JSON object';
    END IF;
    IF workflow_id IS NOT NULL AND workflow_id = '' THEN
        RAISE EXCEPTION 'Workflow ID cannot be an empty string if provided.';
    END IF;
    IF delay_until_epoch_ms IS NOT NULL AND delay_until_epoch_ms < 0 THEN
        RAISE EXCEPTION 'delay_until_epoch_ms must be >= 0';
    END IF;

    v_workflow_id := COALESCE(workflow_id, gen_random_uuid()::TEXT);
    v_owner_xid := gen_random_uuid()::TEXT;
    v_priority := COALESCE(priority, 0);
    v_serialized_inputs := json_build_object(
        'positionalArgs', positional_args,
        'namedArgs', named_args
    )::TEXT;
    v_status := CASE WHEN delay_until_epoch_ms IS NULL THEN 'ENQUEUED' ELSE 'DELAYED' END;

    INSERT INTO "dbos".workflow_status (
        workflow_uuid, status,
        name, class_name, config_name,
        queue_name, deduplication_id, priority, queue_partition_key,
        application_version,
        recovery_attempts,
        workflow_timeout_ms, workflow_deadline_epoch_ms,
        parent_workflow_id, owner_xid, serialization,
        authenticated_user, authenticated_roles,
        delay_until_epoch_ms, application_name
    ) VALUES (
        v_workflow_id, v_status,
        workflow_name, class_name, config_name,
        queue_name, deduplication_id, v_priority, queue_partition_key,
        app_version,
        v_recovery_attempts,
        timeout_ms, deadline_epoch_ms,
        NULL, v_owner_xid, 'portable_json',
        authenticated_user, authenticated_roles,
        delay_until_epoch_ms, application_name
    )
    ON CONFLICT (workflow_uuid)
    DO UPDATE SET
        updated_at = EXCLUDED.updated_at;

    INSERT INTO "dbos".workflow_input (
        workflow_uuid, inputs
    ) VALUES (
        v_workflow_id, v_serialized_inputs
    )
    ON CONFLICT (workflow_uuid) DO NOTHING;

    RETURN v_workflow_id;

EXCEPTION
    WHEN unique_violation THEN
        RAISE EXCEPTION 'DBOS queue duplicated'
            USING DETAIL = format('Workflow %s with queue %s and deduplication ID %s already exists', v_workflow_id, queue_name, deduplication_id),
                ERRCODE = 'unique_violation';
END;
$$ LANGUAGE plpgsql;

-- Migration 132 (Postgres-only tail): re-pin search_path on enqueue_workflow.

ALTER FUNCTION "dbos".enqueue_workflow(
    TEXT, TEXT, JSON[], JSON, TEXT, TEXT, TEXT, TEXT, BIGINT, BIGINT, TEXT, INT4, TEXT, TEXT, TEXT, BIGINT, TEXT
) SET search_path = pg_catalog, pg_temp;

-- Migration 132 (tail): workflow_status timestamps default to statement time.

ALTER TABLE "dbos"."workflow_status"
    ALTER COLUMN "created_at" SET DEFAULT (EXTRACT(EPOCH FROM clock_timestamp()) * 1000.0)::bigint,
    ALTER COLUMN "updated_at" SET DEFAULT (EXTRACT(EPOCH FROM clock_timestamp()) * 1000.0)::bigint;
UPDATE "dbos".dbos_migrations SET version = 132;
-- Migration 133
-- Migration 133: Statement time, as inputs follow their status row: never
-- stamped before its created_at.

ALTER TABLE "dbos"."workflow_input"
    ALTER COLUMN "retention_timestamp" SET DEFAULT (EXTRACT(EPOCH FROM clock_timestamp()) * 1000.0)::bigint;
UPDATE "dbos".dbos_migrations SET version = 133;
-- Migration 134
-- Migration 134: Set with completed_at while workflow archiving is configured;
-- cleared once archived.

ALTER TABLE "dbos"."workflow_status"
    ADD COLUMN IF NOT EXISTS "archive_pending" BOOLEAN DEFAULT NULL;
UPDATE "dbos".dbos_migrations SET version = 134;
-- Migration 135
-- Migration 135: Empty unless archiving is configured; each application's
-- archiver scans its own rows in completion order.

CREATE INDEX CONCURRENTLY IF NOT EXISTS "idx_workflow_status_archive_pending" ON "dbos"."workflow_status" ("application_name", "completed_at", "workflow_uuid") WHERE "archive_pending" IS TRUE;
UPDATE "dbos".dbos_migrations SET version = 135;
-- Migration 136
-- Migration 136: Workflows SUSPENDED awaiting this one's result; woken when it completes.

ALTER TABLE "dbos"."workflow_status"
    ADD COLUMN IF NOT EXISTS "result_waiter_ids" TEXT[] DEFAULT NULL;
UPDATE "dbos".dbos_migrations SET version = 136;
-- Migration 137
-- Migration 137: Durable object a workflow method runs on.

ALTER TABLE "dbos"."workflow_status" ADD COLUMN IF NOT EXISTS "object_name" TEXT DEFAULT NULL;
ALTER TABLE "dbos"."workflow_status" ADD COLUMN IF NOT EXISTS "object_id" TEXT DEFAULT NULL;
UPDATE "dbos".dbos_migrations SET version = 137;
-- Migration 138
-- Migration 138: Durable object state; no foreign key, so deleting workflows
-- never touches it.

CREATE TABLE IF NOT EXISTS "dbos"."durable_object_state" (
    "application_name" TEXT NOT NULL,
    "object_name" TEXT NOT NULL,
    "object_id" TEXT NOT NULL,
    "key" TEXT NOT NULL,
    "value" TEXT NOT NULL,
    "serialization" TEXT,
    "updated_at" BIGINT NOT NULL DEFAULT (EXTRACT(EPOCH FROM clock_timestamp()) * 1000.0)::bigint,
    PRIMARY KEY ("application_name", "object_name", "object_id", "key")
);
UPDATE "dbos".dbos_migrations SET version = 138;
-- Migration 139
-- Migration 139: Schedules targeting a durable object's method, and the
-- partition their runs are enqueued under.

ALTER TABLE "dbos"."workflow_schedules" ADD COLUMN IF NOT EXISTS "object_name" TEXT DEFAULT NULL;
ALTER TABLE "dbos"."workflow_schedules" ADD COLUMN IF NOT EXISTS "object_id" TEXT DEFAULT NULL;
ALTER TABLE "dbos"."workflow_schedules" ADD COLUMN IF NOT EXISTS "queue_partition_key" TEXT DEFAULT NULL;
UPDATE "dbos".dbos_migrations SET version = 139;
-- Migration 140
-- Migration 140: Lists one type of durable object's workflows by date;
-- ordinary workflows add no entries.

CREATE INDEX CONCURRENTLY IF NOT EXISTS "idx_workflow_status_object" ON "dbos"."workflow_status" ("object_name", "created_at") INCLUDE ("application_name") WHERE "object_name" IS NOT NULL;
UPDATE "dbos".dbos_migrations SET version = 140;
-- Migration 141
-- Migration 141: enqueue_workflow gains object_name and object_id; drop the
-- old signature so no ambiguous overload remains.

DROP FUNCTION IF EXISTS "dbos".enqueue_workflow(
    TEXT, TEXT, JSON[], JSON, TEXT, TEXT, TEXT, TEXT, BIGINT, BIGINT, TEXT, INT4, TEXT, TEXT, TEXT, BIGINT, TEXT
);

CREATE OR REPLACE FUNCTION "dbos".enqueue_workflow(
    workflow_name TEXT,
    queue_name TEXT,
    positional_args JSON[] DEFAULT ARRAY[]::JSON[],
    named_args JSON DEFAULT '{}'::JSON,
    class_name TEXT DEFAULT NULL,
    config_name TEXT DEFAULT NULL,
    workflow_id TEXT DEFAULT NULL,
    app_version TEXT DEFAULT NULL,
    timeout_ms BIGINT DEFAULT NULL,
    deadline_epoch_ms BIGINT DEFAULT NULL,
    deduplication_id TEXT DEFAULT NULL,
    priority INT4 DEFAULT NULL,
    queue_partition_key TEXT DEFAULT NULL,
    authenticated_user TEXT DEFAULT NULL,
    authenticated_roles TEXT DEFAULT NULL,
    delay_until_epoch_ms BIGINT DEFAULT NULL,
    application_name TEXT DEFAULT NULL,
    object_name TEXT DEFAULT NULL,
    object_id TEXT DEFAULT NULL
) RETURNS TEXT AS $$
DECLARE
    v_workflow_id TEXT;
    v_serialized_inputs TEXT;
    v_owner_xid TEXT;
    v_recovery_attempts INT4 := 0;
    v_priority INT4;
    v_status TEXT;
BEGIN

    -- Validate required parameters
    IF workflow_name IS NULL OR workflow_name = '' THEN
        RAISE EXCEPTION 'Workflow name cannot be null or empty';
    END IF;
    IF queue_name IS NULL OR queue_name = '' THEN
        RAISE EXCEPTION 'Queue name cannot be null or empty';
    END IF;
    IF named_args IS NOT NULL AND jsonb_typeof(named_args::jsonb) != 'object' THEN
        RAISE EXCEPTION 'Named args must be a JSON object';
    END IF;
    IF workflow_id IS NOT NULL AND workflow_id = '' THEN
        RAISE EXCEPTION 'Workflow ID cannot be an empty string if provided.';
    END IF;
    IF delay_until_epoch_ms IS NOT NULL AND delay_until_epoch_ms < 0 THEN
        RAISE EXCEPTION 'delay_until_epoch_ms must be >= 0';
    END IF;
    IF (object_name IS NULL) != (object_id IS NULL) THEN
        RAISE EXCEPTION 'object_name and object_id must be given together';
    END IF;
    IF object_name = '' OR object_id = '' THEN
        RAISE EXCEPTION 'object_name and object_id cannot be empty strings';
    END IF;
    IF object_name IS NOT NULL AND (class_name IS NOT NULL OR config_name IS NOT NULL) THEN
        RAISE EXCEPTION 'object_name and object_id cannot be combined with class_name or config_name';
    END IF;

    v_workflow_id := COALESCE(workflow_id, gen_random_uuid()::TEXT);
    v_owner_xid := gen_random_uuid()::TEXT;
    v_priority := COALESCE(priority, 0);
    v_serialized_inputs := json_build_object(
        'positionalArgs', positional_args,
        'namedArgs', named_args
    )::TEXT;
    v_status := CASE WHEN delay_until_epoch_ms IS NULL THEN 'ENQUEUED' ELSE 'DELAYED' END;

    INSERT INTO "dbos".workflow_status (
        workflow_uuid, status,
        name, class_name, config_name,
        queue_name, deduplication_id, priority, queue_partition_key,
        application_version,
        recovery_attempts,
        workflow_timeout_ms, workflow_deadline_epoch_ms,
        parent_workflow_id, owner_xid, serialization,
        authenticated_user, authenticated_roles,
        delay_until_epoch_ms, application_name,
        object_name, object_id
    ) VALUES (
        v_workflow_id, v_status,
        workflow_name, class_name, config_name,
        queue_name, deduplication_id, v_priority, queue_partition_key,
        app_version,
        v_recovery_attempts,
        timeout_ms, deadline_epoch_ms,
        NULL, v_owner_xid, 'portable_json',
        authenticated_user, authenticated_roles,
        delay_until_epoch_ms, application_name,
        object_name, object_id
    )
    ON CONFLICT (workflow_uuid)
    DO UPDATE SET
        updated_at = EXCLUDED.updated_at;

    INSERT INTO "dbos".workflow_input (
        workflow_uuid, inputs
    ) VALUES (
        v_workflow_id, v_serialized_inputs
    )
    ON CONFLICT (workflow_uuid) DO NOTHING;

    RETURN v_workflow_id;

EXCEPTION
    WHEN unique_violation THEN
        RAISE EXCEPTION 'DBOS queue duplicated'
            USING DETAIL = format('Workflow %s with queue %s and deduplication ID %s already exists', v_workflow_id, queue_name, deduplication_id),
                ERRCODE = 'unique_violation';
END;
$$ LANGUAGE plpgsql;

-- Migration 141 (Postgres-only tail): pin search_path on the new
-- enqueue_workflow overload. Skipped on CockroachDB, which does not support
-- ALTER FUNCTION ... SET.

ALTER FUNCTION "dbos".enqueue_workflow(
    TEXT, TEXT, JSON[], JSON, TEXT, TEXT, TEXT, TEXT, BIGINT, BIGINT, TEXT, INT4, TEXT, TEXT, TEXT, BIGINT, TEXT, TEXT, TEXT
) SET search_path = pg_catalog, pg_temp;
UPDATE "dbos".dbos_migrations SET version = 141;
-- Migration 142
-- Migration 142: Lists workflows by object ID, with or without the object's type.

CREATE INDEX CONCURRENTLY IF NOT EXISTS "idx_workflow_status_object_id" ON "dbos"."workflow_status" ("object_id", "created_at") INCLUDE ("application_name") WHERE "object_id" IS NOT NULL;
UPDATE "dbos".dbos_migrations SET version = 142;
-- END dbos migrate --print-migrations 131

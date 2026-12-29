-- Set comment to column: "kind" on table: "emails"
COMMENT ON COLUMN "emails"."kind" IS 'Which email it is: order_confirmation, order_cancellation, order_refund, lottery_loss, resale_entry_ended, resale_sold, user_verification, passkey_registration_link, passkey_change, sign_in_links, email_verification_code, email_address_taken, email_change_requested, email_change_done';
-- Modify "users" table
ALTER TABLE "users" ADD COLUMN "email_verified" boolean NOT NULL DEFAULT false;
-- Set comment to column: "email_verified" on table: "users"
COMMENT ON COLUMN "users"."email_verified" IS 'Whether the user confirmed email with the code of an EmailVerification. The payment gates and passkey recovery read it.';
-- Create "email_verifications" table
CREATE TABLE "email_verifications" (
  "id" uuid NOT NULL,
  "user_id" uuid NOT NULL,
  "email" text NOT NULL,
  "attempts" smallint NOT NULL,
  "create_time" timestamptz NOT NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "uq_email_verifications_user_id" UNIQUE ("user_id"),
  CONSTRAINT "email_verifications_user_id_fkey" FOREIGN KEY ("user_id") REFERENCES "users" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "chk_email_verifications_attempts" CHECK ((attempts >= 0) AND (attempts <= 5)),
  CONSTRAINT "chk_email_verifications_email_len" CHECK (char_length(email) <= 165),
  CONSTRAINT "chk_email_verifications_id_uuidv7" CHECK ("substring"((id)::text, 15, 1) = '7'::text)
);
-- Set comment to table: "email_verifications"
COMMENT ON TABLE "email_verifications" IS 'The one confirmation of an email address each user has in progress; a new one replaces it and confirming removes it.';
-- Set comment to column: "id" on table: "email_verifications"
COMMENT ON COLUMN "email_verifications"."id" IS 'UUIDv7; the code emailed to the address follows from it and a secret key.';
-- Set comment to column: "user_id" on table: "email_verifications"
COMMENT ON COLUMN "email_verifications"."user_id" IS 'The user who confirms the address';
-- Set comment to column: "email" on table: "email_verifications"
COMMENT ON COLUMN "email_verifications"."email" IS 'The address the code is sent to: the user''s own or one they want to change to (at most 165 characters)';
-- Set comment to column: "attempts" on table: "email_verifications"
COMMENT ON COLUMN "email_verifications"."attempts" IS 'How many codes were tried against it (0 to 5)';
-- Set comment to column: "create_time" on table: "email_verifications"
COMMENT ON COLUMN "email_verifications"."create_time" IS 'When the user asked for it; the code works for 1 hour from it';

-- OpenSpec change require-verified-email-before-payment. The fan API stores the
-- EmailVerification a fan asks for and starts, with it, the workflow that emails
-- the code and, for a change from a verified address, the notice to the old
-- address. Confirming it changes the User's email. The workflow worker reads the
-- EmailVerification it emails; its own workflows need no start function.
CREATE FUNCTION app.start_send_email_verification(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('send-email-verification', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_send_email_verification(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow send-email-verification once per id.';
REVOKE ALL ON FUNCTION app.start_send_email_verification(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

CREATE FUNCTION app.start_notify_email_change(
  p_id text, p_input json, p_queue text, p_timeout_ms bigint, p_delay_ms bigint,
  p_priority integer, p_partition_key text, p_attributes jsonb
) RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$ SELECT app.enqueue_process_workflow('notify-email-change', p_id, p_input, p_queue, p_timeout_ms, p_delay_ms, p_priority, p_partition_key, p_attributes) $$;
COMMENT ON FUNCTION app.start_notify_email_change(text, json, text, bigint, bigint, integer, text, jsonb) IS
  'Starts the workflow notify-email-change once per id.';
REVOKE ALL ON FUNCTION app.start_notify_email_change(text, json, text, bigint, bigint, integer, text, jsonb) FROM PUBLIC;

GRANT EXECUTE ON FUNCTION app.start_send_email_verification(text, json, text, bigint, bigint, integer, text, jsonb) TO fan_api;
GRANT EXECUTE ON FUNCTION app.start_notify_email_change(text, json, text, bigint, bigint, integer, text, jsonb) TO fan_api;

GRANT SELECT, INSERT, UPDATE (attempts), DELETE ON app.email_verifications TO fan_api;
GRANT UPDATE (email, email_verified) ON app.users TO fan_api;
GRANT SELECT ON app.email_verifications TO workflow_worker;

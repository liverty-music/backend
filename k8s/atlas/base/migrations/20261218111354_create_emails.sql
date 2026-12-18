-- Create "emails" table
CREATE TABLE "emails" (
  "id" uuid NOT NULL,
  "kind" text NOT NULL,
  "create_time" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("id"),
  CONSTRAINT "chk_emails_id_uuidv7" CHECK ("substring"((id)::text, 15, 1) = '7'::text),
  CONSTRAINT "chk_emails_kind" CHECK (kind <> ''::text)
);
-- Set comment to table: "emails"
COMMENT ON TABLE "emails" IS 'Email log: one record per email the product decided to send, with its kind. The address, subject and body are not kept; the mail service holds the sent message and is asked for it by this id (metadata email_id).';
-- Set comment to column: "id" on table: "emails"
COMMENT ON COLUMN "emails"."id" IS 'Unique email identifier (UUIDv7, application-generated). Sent to the mail service as the email_id metadata of the message, so a send that ran again can find the message it already sent.';
-- Set comment to column: "kind" on table: "emails"
COMMENT ON COLUMN "emails"."kind" IS 'Which email it is: order_confirmation, order_cancellation, order_refund, lottery_loss, resale_entry_ended, resale_sold, user_verification, passkey_registration_link, passkey_change, sign_in_links';
-- Set comment to column: "create_time" on table: "emails"
COMMENT ON COLUMN "emails"."create_time" IS 'Timestamp when the send was decided and the record created';

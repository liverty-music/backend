-- Modify "settlements" table
ALTER TABLE "settlements" DROP CONSTRAINT "chk_settlements_status", ADD CONSTRAINT "chk_settlements_status" CHECK (status = ANY (ARRAY[1, 2, 3, 4])), ADD CONSTRAINT "chk_settlements_releasing_claim" CHECK ((status <> 4) OR (release_claim IS NOT NULL)), ADD COLUMN "release_claim" uuid NULL;
-- Set comment to table: "settlements"
COMMENT ON TABLE "settlements" IS 'Payout record for one Order. Holds the captured platform charge until the release gate passes (the event''s start + dispute buffer), then tracks the Transfer(s) that pay out the Organizer net share. Platform fee = un-transferred remainder (no fee split row). status: 1=Held, 2=Released, 3=Reversed, 4=Releasing.';
-- Set comment to column: "status" on table: "settlements"
COMMENT ON COLUMN "settlements"."status" IS 'Settlement lifecycle: 1=Held (gate not passed), 2=Released (Transfer(s) created), 3=Reversed (transfer_reversal clawback applied), 4=Releasing (a release claimed it and is paying it out)';
-- Set comment to column: "release_time" on table: "settlements"
COMMENT ON COLUMN "settlements"."release_time" IS 'When the settlement was released (Transfer(s) created). NULL while Held or Releasing.';
-- Set comment to column: "release_claim" on table: "settlements"
COMMENT ON COLUMN "settlements"."release_claim" IS 'The release that claimed the settlement (UUIDv7); set while Releasing, kept once Released, NULL otherwise';
-- Create "disputes" table
CREATE TABLE "disputes" (
  "id" uuid NOT NULL,
  "order_id" uuid NOT NULL,
  "provider_dispute_id" text NOT NULL,
  "inquiry" boolean NOT NULL,
  "reason" smallint NOT NULL,
  "amount" bigint NOT NULL,
  "status" smallint NOT NULL,
  "evidence_due_time" timestamptz NULL,
  "evidence_submit_time" timestamptz NULL,
  "open_time" timestamptz NOT NULL,
  "close_time" timestamptz NULL,
  "settle_time" timestamptz NULL,
  "provider_payout_reversal_ids" text[] NOT NULL DEFAULT '{}',
  PRIMARY KEY ("id"),
  CONSTRAINT "disputes_order_id_fkey" FOREIGN KEY ("order_id") REFERENCES "orders" ("id") ON UPDATE NO ACTION ON DELETE RESTRICT,
  CONSTRAINT "chk_disputes_amount_positive" CHECK (amount > 0),
  CONSTRAINT "chk_disputes_id_uuidv7" CHECK ("substring"((id)::text, 15, 1) = '7'::text),
  CONSTRAINT "chk_disputes_provider_dispute_id_length" CHECK ((char_length(provider_dispute_id) >= 1) AND (char_length(provider_dispute_id) <= 255)),
  CONSTRAINT "chk_disputes_reason" CHECK ((reason >= 1) AND (reason <= 8)),
  CONSTRAINT "chk_disputes_settle_time" CHECK ((settle_time IS NULL) OR (status = ANY (ARRAY[3, 5]))),
  CONSTRAINT "chk_disputes_status" CHECK ((status >= 1) AND (status <= 5))
);
-- Create index "idx_disputes_order_id" to table: "disputes"
CREATE INDEX "idx_disputes_order_id" ON "disputes" ("order_id");
-- Create index "uq_disputes_provider_dispute_id" to table: "disputes"
CREATE UNIQUE INDEX "uq_disputes_provider_dispute_id" ON "disputes" ("provider_dispute_id");
-- Set comment to table: "disputes"
COMMENT ON TABLE "disputes" IS 'A cardholder''s claim, filed through their card issuer, against the captured payment of an Order. status: 1=Open, 2=Contested, 3=Accepted, 4=Won, 5=Lost. An Order with an open (1, 2) or unsettled (3, 5 without settle_time) dispute is disputed: no payout, resale or cancellation refund.';
-- Set comment to column: "id" on table: "disputes"
COMMENT ON COLUMN "disputes"."id" IS 'Unique dispute identifier (UUIDv7, application-generated)';
-- Set comment to column: "order_id" on table: "disputes"
COMMENT ON COLUMN "disputes"."order_id" IS 'The Order whose payment is disputed; one Order can have several disputes';
-- Set comment to column: "provider_dispute_id" on table: "disputes"
COMMENT ON COLUMN "disputes"."provider_dispute_id" IS 'The payment provider''s ID for the dispute (e.g. Stripe "du_..."); meaningful only to the provider';
-- Set comment to column: "inquiry" on table: "disputes"
COMMENT ON COLUMN "disputes"."inquiry" IS 'Whether the issuer has only asked for information, with no money taken back; only changes from true to false, when the inquiry escalates';
-- Set comment to column: "reason" on table: "disputes"
COMMENT ON COLUMN "disputes"."reason" IS 'What the cardholder claims: 1=Fraud, 2=NotReceived, 3=Unrecognized, 4=CreditNotProcessed, 5=Duplicate, 6=Other, 7=NotAsDescribed, 8=Compliance';
-- Set comment to column: "amount" on table: "disputes"
COMMENT ON COLUMN "disputes"."amount" IS 'The disputed amount in whole yen; may differ from the Order''s amount';
-- Set comment to column: "status" on table: "disputes"
COMMENT ON COLUMN "disputes"."status" IS 'Lifecycle: 1=Open, 2=Contested, 3=Accepted, 4=Won, 5=Lost';
-- Set comment to column: "evidence_due_time" on table: "disputes"
COMMENT ON COLUMN "disputes"."evidence_due_time" IS 'The last moment the payment provider accepts evidence; NULL when it accepts none; replaced when an inquiry escalates';
-- Set comment to column: "evidence_submit_time" on table: "disputes"
COMMENT ON COLUMN "disputes"."evidence_submit_time" IS 'When the platform''s evidence was submitted; NULL until Contested';
-- Set comment to column: "open_time" on table: "disputes"
COMMENT ON COLUMN "disputes"."open_time" IS 'When the card issuer opened the dispute';
-- Set comment to column: "close_time" on table: "disputes"
COMMENT ON COLUMN "disputes"."close_time" IS 'When the dispute was accepted or its outcome recorded; NULL while Open or Contested';
-- Set comment to column: "settle_time" on table: "disputes"
COMMENT ON COLUMN "disputes"."settle_time" IS 'When the money outcome of a Lost or Accepted dispute was applied; NULL until then, and always for a Won one';
-- Set comment to column: "provider_payout_reversal_ids" on table: "disputes"
COMMENT ON COLUMN "disputes"."provider_payout_reversal_ids" IS 'The payment provider''s IDs for the claw-backs of the Organizer''s share made for this dispute alone (a partial dispute after the payout)';
-- Set comment to index: "idx_disputes_order_id" on table: "disputes"
COMMENT ON INDEX "idx_disputes_order_id" IS 'Optimizes reading the disputes of an Order and the disputed check of a release, a resale and a delete';
-- Set comment to index: "uq_disputes_provider_dispute_id" on table: "disputes"
COMMENT ON INDEX "uq_disputes_provider_dispute_id" IS 'One Dispute per provider dispute, however often its notices are delivered';

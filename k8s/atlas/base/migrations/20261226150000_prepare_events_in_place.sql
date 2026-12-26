-- A DRAFT row was stored before an EventDraft lived on the event itself and has
-- no draft columns, which this backend cannot read. No Organizer has one in
-- production (OpenSpec change keep-one-event-per-concert, design.md "Migration
-- Plan"); stop instead of leaving one behind.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM "app"."events" WHERE "publish_state" = 'DRAFT') THEN
    RAISE EXCEPTION 'events holds DRAFT rows: convert them into event drafts before this migration';
  END IF;
END
$$;
-- One Event row per concert (OpenSpec change keep-one-event-per-concert,
-- design "Migration Plan" step 1, expand). The former backend goes on working
-- as long as no Organizer saves an EventDraft until every process runs the new
-- release: it writes no draft column and cannot read an event without a
-- series_id.

-- The exclusion constraint of the next step compares a uuid and a date for
-- equality in a GiST index. Installed into the search path's first schema, as
-- pg_trgm was.
CREATE EXTENSION IF NOT EXISTS btree_gist;

-- Modify "events" table
ALTER TABLE "events" ADD CONSTRAINT "chk_events_draft_columns" CHECK (((draft_series_id IS NOT NULL) AND (draft_listed_venue_name IS NOT NULL) AND (draft_per_account_limit IS NOT NULL)) OR ((draft_series_id IS NULL) AND (draft_listed_venue_name IS NULL) AND (draft_per_account_limit IS NULL) AND (draft_local_start_time IS NULL) AND (draft_local_open_time IS NULL))), ADD CONSTRAINT "chk_events_draft_excludes_publish_state" CHECK ((draft_series_id IS NULL) OR (publish_state IS NULL)), ADD CONSTRAINT "chk_events_draft_listed_venue_name" CHECK ((char_length(draft_listed_venue_name) >= 1) AND (char_length(draft_listed_venue_name) <= 255)), ADD CONSTRAINT "chk_events_draft_local_times_whole_minutes" CHECK ((EXTRACT(second FROM draft_local_start_time) = (0)::numeric) AND (EXTRACT(second FROM draft_local_open_time) = (0)::numeric)), ADD CONSTRAINT "chk_events_draft_per_account_limit" CHECK ((draft_per_account_limit >= 1) AND (draft_per_account_limit <= 10)), ADD CONSTRAINT "chk_events_has_series" CHECK ((series_id IS NOT NULL) OR (draft_series_id IS NOT NULL)), ADD CONSTRAINT "chk_events_outside_catalog" CHECK ((series_id IS NOT NULL) OR ((publish_state IS NULL) AND (listed_venue_name IS NULL) AND (local_start_time IS NULL) AND (local_open_time IS NULL))), ALTER COLUMN "series_id" DROP NOT NULL, ADD COLUMN "draft_series_id" uuid NULL, ADD COLUMN "draft_local_start_time" time NULL, ADD COLUMN "draft_local_open_time" time NULL, ADD COLUMN "draft_listed_venue_name" text NULL, ADD COLUMN "draft_per_account_limit" integer NULL, ADD CONSTRAINT "events_draft_series_id_fkey" FOREIGN KEY ("draft_series_id") REFERENCES "series" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION;
-- Create index "idx_events_draft_series_id" to table: "events"
CREATE INDEX "idx_events_draft_series_id" ON "events" ("draft_series_id") WHERE (draft_series_id IS NOT NULL);
-- Set comment to table: "events"
COMMENT ON TABLE "events" IS 'A single performance on a specific date at a specific venue, one row per concert. It is in the catalog (series_id set), is being prepared by an Organizer (draft_series_id set, its EventDraft), or both.';
-- Set comment to column: "series_id" on table: "events"
COMMENT ON COLUMN "events"."series_id" IS 'The series the event belongs to in the catalog, which fans see; NULL for an event only its Organizer knows. Series is a grouping parent, not a component of event identity.';
-- Set comment to column: "draft_series_id" on table: "events"
COMMENT ON COLUMN "events"."draft_series_id" IS 'The first-party series the EventDraft will be published in; set exactly when the event has an EventDraft, which fans never see';
-- Set comment to column: "draft_local_start_time" on table: "events"
COMMENT ON COLUMN "events"."draft_local_start_time" IS 'Start time of the EventDraft, read like local_start_time; NULL when unknown';
-- Set comment to column: "draft_local_open_time" on table: "events"
COMMENT ON COLUMN "events"."draft_local_open_time" IS 'Doors-open time of the EventDraft, read like local_start_time; NULL when unknown';
-- Set comment to column: "draft_listed_venue_name" on table: "events"
COMMENT ON COLUMN "events"."draft_listed_venue_name" IS 'Venue name of the EventDraft as the Organizer member saw it, 1 to 255 characters';
-- Set comment to column: "draft_per_account_limit" on table: "events"
COMMENT ON COLUMN "events"."draft_per_account_limit" IS 'Per-account limit of the EventDraft, 1 to 10';
-- Set comment to index: "idx_events_draft_series_id" on table: "events"
COMMENT ON INDEX "idx_events_draft_series_id" IS 'Finds the events a first-party series is preparing';
-- Create "event_draft_artists" table
CREATE TABLE "event_draft_artists" (
  "event_id" uuid NOT NULL,
  "artist_id" uuid NOT NULL,
  PRIMARY KEY ("event_id", "artist_id"),
  CONSTRAINT "event_draft_artists_artist_id_fkey" FOREIGN KEY ("artist_id") REFERENCES "artists" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "event_draft_artists_event_id_fkey" FOREIGN KEY ("event_id") REFERENCES "events" ("id") ON UPDATE NO ACTION ON DELETE CASCADE
);
-- Set comment to table: "event_draft_artists"
COMMENT ON TABLE "event_draft_artists" IS 'The artists who will perform at an event as its EventDraft has them; rows exist only while the event has an EventDraft';
-- Set comment to column: "event_id" on table: "event_draft_artists"
COMMENT ON COLUMN "event_draft_artists"."event_id" IS 'The event being prepared';
-- Set comment to column: "artist_id" on table: "event_draft_artists"
COMMENT ON COLUMN "event_draft_artists"."artist_id" IS 'The performing artist';

-- organizer-console-api writes of the EventDraft: the draft columns of its
-- events, the other listed venue names a publish keeps, the draft performers,
-- and the TicketStocks and Scanners a merge of two events moves. Pattern of
-- 20261010010000; the loop skips a role that does not exist here.
DO $$
DECLARE
  iam_role TEXT;
BEGIN
  FOR iam_role IN
    SELECT rolname FROM pg_roles WHERE rolname LIKE 'organizer-console-api@%.iam'
  LOOP
    EXECUTE format('GRANT UPDATE (other_listed_venue_names, draft_series_id, draft_local_start_time, draft_local_open_time, draft_listed_venue_name, draft_per_account_limit) ON events TO %I', iam_role);
    EXECUTE format('GRANT INSERT, DELETE ON event_draft_artists TO %I', iam_role);
    EXECUTE format('GRANT UPDATE (event_id) ON ticket_stocks TO %I', iam_role);
    EXECUTE format('GRANT UPDATE (event_id) ON scanners TO %I', iam_role);
  END LOOP;
END
$$;

-- The workflow worker discards EventDrafts when it deletes an Organizer. Its
-- user holds what fan-api holds (20261223110000), which has no EXECUTE here.
DO $$
DECLARE
  iam_role TEXT;
BEGIN
  FOR iam_role IN
    SELECT rolname FROM pg_roles WHERE rolname LIKE 'workflow-worker@%.iam'
  LOOP
    EXECUTE format('GRANT EXECUTE ON FUNCTION delete_ticket_stock(UUID) TO %I', iam_role);
  END LOOP;
END
$$;

-- The process roles of 20261226094609 hold what the code of this change uses:
-- the writes of one Event row (save, publish, merge, removal) and the deletion
-- of an Organizer by the workflow worker. internal/testutil/dbprivilege fails
-- when they differ. A REVOKE takes back what only the former code used; no
-- database user is a member of a role yet.
-- admin-console-api
GRANT DELETE ON app.concert_artists TO admin_console_api;
GRANT SELECT, INSERT, DELETE ON app.event_draft_artists TO admin_console_api;
GRANT UPDATE (draft_listed_venue_name, draft_local_open_time, draft_local_start_time, draft_per_account_limit, draft_series_id, local_event_date, per_account_limit, publish_state, series_id, venue_id) ON app.events TO admin_console_api;
GRANT UPDATE (event_id) ON app.scanners TO admin_console_api;
GRANT DELETE ON app.ticket_journeys TO admin_console_api;
GRANT DELETE ON app.ticket_sale_events TO admin_console_api;
GRANT UPDATE (event_id) ON app.ticket_stocks TO admin_console_api;
REVOKE SELECT ON app.concerts FROM admin_console_api;
REVOKE DELETE ON app.organizers FROM admin_console_api;
REVOKE SELECT ON app.payout_accounts FROM admin_console_api;
REVOKE DELETE ON app.series_images FROM admin_console_api;
REVOKE UPDATE (id) ON app.ticket_stocks FROM admin_console_api;

-- organizer-console-api
GRANT SELECT, INSERT, DELETE ON app.event_draft_artists TO organizer_console_api;
GRANT UPDATE (draft_listed_venue_name, draft_local_open_time, draft_local_start_time, draft_per_account_limit, draft_series_id, other_listed_venue_names) ON app.events TO organizer_console_api;
GRANT UPDATE (event_id) ON app.scanners TO organizer_console_api;
GRANT UPDATE (event_id) ON app.ticket_stocks TO organizer_console_api;

-- workflow-worker
GRANT EXECUTE ON FUNCTION app.delete_ticket_stock TO workflow_worker;
GRANT DELETE ON app.admissions TO workflow_worker;
GRANT DELETE ON app.card_authorizations TO workflow_worker;
GRANT DELETE ON app.checkouts TO workflow_worker;
GRANT DELETE ON app.disputes TO workflow_worker;
GRANT SELECT, INSERT, DELETE ON app.event_draft_artists TO workflow_worker;
GRANT UPDATE (draft_listed_venue_name, draft_local_open_time, draft_local_start_time, draft_per_account_limit, draft_series_id, listed_venue_name, local_event_date, per_account_limit, publish_state, series_id, venue_id) ON app.events TO workflow_worker;
GRANT DELETE ON app.lottery_entries TO workflow_worker;
GRANT DELETE ON app.orders TO workflow_worker;
GRANT UPDATE (id), DELETE ON app.organizers TO workflow_worker;
GRANT SELECT, DELETE ON app.rejected_scans TO workflow_worker;
GRANT DELETE ON app.resale_entries TO workflow_worker;
GRANT DELETE ON app.resale_listings TO workflow_worker;
GRANT DELETE ON app.scanners TO workflow_worker;
GRANT DELETE ON app.settlements TO workflow_worker;
GRANT DELETE ON app.ticket_sales TO workflow_worker;
GRANT DELETE ON app.tickets TO workflow_worker;
REVOKE SELECT ON app.concerts FROM workflow_worker;

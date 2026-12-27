-- One concert is one Event row (OpenSpec change keep-one-event-per-concert,
-- design "Migration Plan" step 3, contract). Every process already runs the
-- release that decides an Event's identity by the constraint added here.
--
-- Adding the constraint locks events while it reads every row. Give up rather
-- than queue writes behind a lock that another transaction holds.
SET LOCAL lock_timeout = '5s';

-- The duplicates verified against the concert's official page. Each pair is
-- merged as Concert.Merge merges two discovered events. A pair whose rows no
-- longer both exist is skipped, so the migration runs on any database. A row
-- it does not know that breaks the constraint stops the migration, to be
-- checked and added here.
DO $$
DECLARE
  pair RECORD;
  src events%ROWTYPE;
BEGIN
  FOR pair IN
    SELECT p.source::uuid AS source, p.target::uuid AS target
    FROM (VALUES
      ('01a05c5e-1856-77fb-8953-1b32fc8501e5', '01a06bac-1096-781c-b238-f39d077e653c'),
      ('01a05c43-82b6-76a3-9ccb-8f4eaae927b2', '01a06bac-1370-7f02-861d-7a9a7563d778'),
      ('01a28226-07a0-7119-bc16-57eac3e492ed', '01a2a222-defa-7e53-9a1e-10b2fd5f0ba6'),
      ('01a10f44-5a42-7f3e-bab5-9035cbc3005f', '01a05c68-0b87-7e4d-81ad-369b1eed3d93')
    ) AS p(source, target)
    WHERE (SELECT count(*) FROM events e WHERE e.id IN (p.source::uuid, p.target::uuid)) = 2
  LOOP
    -- The pair is locked as Concert.Merge locks it, Series before events: a
    -- ticket sale, journey or performer written meanwhile is then waited for
    -- and moved, or fails, instead of going with the source.
    PERFORM 1 FROM series WHERE id IN (SELECT e.series_id FROM events e WHERE e.id IN (pair.source, pair.target))
      ORDER BY id FOR UPDATE;
    PERFORM 1 FROM events WHERE id IN (pair.source, pair.target) ORDER BY id FOR UPDATE;

    -- A discovered event has no EventDraft, publish state or tickets.
    IF EXISTS (
      SELECT 1 FROM events e WHERE e.id IN (pair.source, pair.target)
        AND (e.draft_series_id IS NOT NULL OR e.publish_state IS NOT NULL)
    ) OR EXISTS (SELECT 1 FROM ticket_stocks s WHERE s.event_id IN (pair.source, pair.target)) THEN
      RAISE EXCEPTION 'events % and % are no longer discovered events: merge them by hand', pair.source, pair.target;
    END IF;

    -- A discovered Series' last event with a ticket sale is not merged away:
    -- the sale would be left where no fan can find it.
    IF EXISTS (
      SELECT 1 FROM events e
      WHERE e.id = pair.source
        AND EXISTS (SELECT 1 FROM series s WHERE s.id = e.series_id AND s.organizer_id IS NULL)
        AND EXISTS (SELECT 1 FROM ticket_sales ts WHERE ts.series_id = e.series_id)
        AND NOT EXISTS (SELECT 1 FROM events o WHERE o.series_id = e.series_id AND o.id <> e.id)
    ) THEN
      RAISE EXCEPTION 'event % is the last of a series with a ticket sale: merge it by hand', pair.source;
    END IF;

    INSERT INTO concerts (event_id) VALUES (pair.target) ON CONFLICT DO NOTHING;
    INSERT INTO concert_artists (event_id, artist_id)
      SELECT pair.target, ca.artist_id FROM concert_artists ca WHERE ca.event_id = pair.source
      ON CONFLICT DO NOTHING;
    -- A fan's journey for the target wins.
    INSERT INTO ticket_journeys (user_id, event_id, status, status_set_by)
      SELECT tj.user_id, pair.target, tj.status, tj.status_set_by FROM ticket_journeys tj WHERE tj.event_id = pair.source
      ON CONFLICT (user_id, event_id) DO NOTHING;
    INSERT INTO ticket_sale_events (ticket_sale_id, event_id)
      SELECT tse.ticket_sale_id, pair.target FROM ticket_sale_events tse
      JOIN ticket_sales ts ON ts.id = tse.ticket_sale_id
      WHERE tse.event_id = pair.source
        AND (ts.find_time IS NULL OR ts.series_id = (SELECT series_id FROM events WHERE id = pair.target))
      ON CONFLICT DO NOTHING;
    -- The source goes before the target takes its details, so the two never
    -- hold one slot at once. Its performers, journeys and sale links cascade
    -- with it. Its Series stays.
    SELECT * INTO src FROM events WHERE id = pair.source;
    DELETE FROM events WHERE id = pair.source;
    -- The target keeps what it knows and is also listed under the source's
    -- venue names.
    UPDATE events t SET
      local_start_time = COALESCE(t.local_start_time, src.local_start_time),
      local_open_time = COALESCE(t.local_open_time, src.local_open_time),
      other_listed_venue_names = t.other_listed_venue_names || ARRAY(
        SELECT DISTINCT n FROM unnest(src.listed_venue_name || src.other_listed_venue_names) AS n
        WHERE n IS DISTINCT FROM t.listed_venue_name AND NOT n = ANY (t.other_listed_venue_names)
      )
    WHERE t.id = pair.target;
  END LOOP;
END
$$;

ALTER TABLE "events" ADD CONSTRAINT "chk_events_publish_state" CHECK (publish_state <> 'DRAFT'::event_publish_state);
-- An unknown start time overlaps every start time of its day.
ALTER TABLE "events" ADD CONSTRAINT "ex_events_identity" EXCLUDE USING gist (
  venue_id WITH =,
  local_event_date WITH =,
  (CASE WHEN COALESCE(draft_local_start_time, local_start_time) IS NULL
    THEN int4range(NULL, NULL)
    ELSE int4range(
      EXTRACT(EPOCH FROM COALESCE(draft_local_start_time, local_start_time))::int,
      EXTRACT(EPOCH FROM COALESCE(draft_local_start_time, local_start_time))::int + 1)
  END) WITH &&
) DEFERRABLE INITIALLY IMMEDIATE;
DROP INDEX "uq_events_natural_key";
DROP TABLE "_merge_same_concerts_backup";

-- Set comment to column: "publish_state" on table: "events"
COMMENT ON COLUMN "events"."publish_state" IS 'Publish lifecycle of an event of a first-party series (PUBLISHED / CANCELLED). NULL for an event of a discovered series and for one only its Organizer knows; DRAFT is not stored, it is what the Organizer API answers for an event with an EventDraft.';
COMMENT ON TYPE event_publish_state IS 'Publish lifecycle of an event of a first-party series: PUBLISHED (live), CANCELLED (terminal, keeps its slot). DRAFT is never stored.';
COMMENT ON CONSTRAINT ex_events_identity ON "events" IS 'Physical identity of a performance: one event per (venue, local date, local start time), whether the start time is the one fans see or the EventDraft''s, and only one event per (venue, local date) while a start time is unknown. CANCELLED events count, so a cancelled concert is not stored again. Deferrable so that two dates of one day can trade their start times in one transaction.';

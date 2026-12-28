-- The identity rule counts both start times of an Event: the one fans see and
-- the EventDraft's (OpenSpec change keep-one-event-per-concert, design "Verify
-- findings"). Production held no EventDraft when this was written (2,377 events,
-- none with draft_series_id, no pair the new constraint refuses; 2026-12-28).
--
-- Replacing the constraint locks events while it reads every row. Give up rather
-- than queue writes behind a lock that another transaction holds.
SET LOCAL lock_timeout = '5s';

-- Modify "events" table
ALTER TABLE "events" DROP CONSTRAINT "ex_events_identity", ADD CONSTRAINT "ex_events_identity" EXCLUDE USING GIST ("venue_id" WITH =, "local_event_date" WITH =, (
CASE
    WHEN ((local_start_time IS NULL) AND (draft_local_start_time IS NULL)) THEN int4multirange(int4range(NULL::integer, NULL::integer))
    ELSE (
    CASE
        WHEN (local_start_time IS NULL) THEN int4multirange()
        ELSE int4multirange(int4range((EXTRACT(epoch FROM local_start_time))::integer, ((EXTRACT(epoch FROM local_start_time))::integer + 1)))
    END +
    CASE
        WHEN (draft_local_start_time IS NULL) THEN int4multirange()
        ELSE int4multirange(int4range((EXTRACT(epoch FROM draft_local_start_time))::integer, ((EXTRACT(epoch FROM draft_local_start_time))::integer + 1)))
    END)
END) WITH &&) DEFERRABLE;

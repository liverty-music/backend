-- One concert is one Event row (OpenSpec change keep-one-event-per-concert,
-- task 5.4): one Artist's concert on one date stored as two Events at two
-- Venues. Each pair was verified against the concert's official page, and the
-- target is the Event at the Venue that page names. Pairs are merged as in
-- 20261227100000_one_event_per_concert.sql: the target keeps its id, Venue and
-- Series and is also listed under the source's venue names. A pair whose rows
-- no longer both exist is skipped, so the migration runs on any database.
SET LOCAL lock_timeout = '5s';

DO $$
DECLARE
  pair RECORD;
  src events%ROWTYPE;
BEGIN
  FOR pair IN
    SELECT p.source::uuid AS source, p.target::uuid AS target
    FROM (VALUES
      -- Omoinotake 2026-10-09, TIDES
      ('01a10f36-3d74-7e0e-8e0b-0790d4fd75da', '01a05c52-329b-71af-ab83-f4b9991cd093'),
      -- WurtS 2026-11-11, Nagoya CLUB QUATTRO
      ('01a05c7a-c780-7d49-858d-4a2c3d170ee8', '01a10f4f-c80f-7c71-9727-0c42ade03b46'),
      -- tuki. 2026-12-02, Niterra forest hall
      ('01a10f32-3146-78d5-a92c-bdaf140fd042', '01a06ba9-f4ba-7c98-9ae1-b2055b78b194'),
      -- Don Diablo 2026-12-05, Ritter Butzke
      ('01a1a5ce-6c2f-7f19-aa33-0d93d8d8ee4a', '01a10f5b-6659-7920-9e31-334e4b740976'),
      -- Phoebe Bridgers 2026-12-08, PSD Bank Dome
      ('01a05c80-b47b-77c4-9f8f-a219d83094da', '01a10f52-7d36-757b-9a76-11470cfd3688'),
      -- JPEGMAFIA 2027-02-16, Trabendo
      ('01a10f24-dc64-79d0-bcf2-ec1bb48ec58e', '01a2697b-4cf8-78b3-a9dd-0acfe0ae15c8'),
      -- JPEGMAFIA 2027-02-17, Essigfabrik
      ('01a10f24-dd3f-78b7-b6c4-2ae8ea088453', '01a2697b-4cfb-7fc1-adf5-f2b4805aae45'),
      -- JPEGMAFIA 2027-02-21, O2 Ritz Manchester
      ('01a10f24-df43-71aa-93b8-788f10ede2ad', '01a2697b-4d02-788f-a0b4-a7aa742b0032'),
      -- JPEGMAFIA 2027-02-26, Electric Brixton
      ('01a10f24-e1f8-7cd9-ab2d-190eaa36e125', '01a2697b-4d0e-7f18-8468-83a235387c5d'),
      -- Clutch 2027-02-27, Green Bay
      ('01a2697b-e0e9-7b55-8bd2-b51ac4ac7d00', '01a21dce-8078-745c-8314-dc0bf7c8b567'),
      -- Lucky Kilimanjaro 2027-03-06, Hiroshima CLUB QUATTRO
      ('01a1966b-30e3-71cd-bb99-7b64530e4b2a', '01a05c4c-c3c2-72c7-bdef-fefb7bea16d3'),
      -- Aimyon 2027-04-21, Nagoya
      ('01a10f2a-4a43-7952-898e-bcd4297fc64e', '01a05c45-d4b1-7819-b437-76b14e0eadf6'),
      -- Aimyon 2027-04-22, Nagoya
      ('01a10f2a-4a51-7a1b-8d73-40764c7771c7', '01a05c45-d4cd-79e1-aa65-3aaddc741359'),
      -- Kygo 2027-04-30, Coliseo GNP Seguros
      ('01a26190-efa7-7b8c-b917-41df90ab6dc7', '01a19678-3c4b-746e-b5ef-80ba690d9e9b'),
      -- Slash 2027-05-22, Hard Rock Live
      ('01a1347e-fcf8-7027-a160-35afa7730257', '01a29cfe-dba2-7764-8514-e956955d7aaa'),
      -- Aimyon 2027-06-05, Nagoya
      ('01a10f2a-4a76-7c20-9199-7036b28dba9a', '01a05c45-d813-7ceb-aa0b-dcebcdde3038'),
      -- Aimyon 2027-06-06, Nagoya
      ('01a10f2a-4a82-7e7e-ae11-65d0f7915293', '01a05c45-d829-7575-b6a7-8776455301fc')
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

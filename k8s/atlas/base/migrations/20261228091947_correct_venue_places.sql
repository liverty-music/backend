-- Create "_correct_venue_places_backup" table
CREATE TABLE "_correct_venue_places_backup" (
  "id" uuid NOT NULL DEFAULT uuidv7(),
  "entity" text NOT NULL,
  "row_data" jsonb NOT NULL,
  PRIMARY KEY ("id")
);
-- Set comment to table: "_correct_venue_places_backup"
COMMENT ON TABLE "_correct_venue_places_backup" IS 'One-time rollback snapshot of the correction of stored venue places (correct-venue-places D6): every row the migration deleted or changed, as it was before, venues without their coordinates. No code reads it';
-- Set comment to column: "id" on table: "_correct_venue_places_backup"
COMMENT ON COLUMN "_correct_venue_places_backup"."id" IS 'Surrogate key (UUIDv7), in the order the rows were saved';
-- Set comment to column: "entity" on table: "_correct_venue_places_backup"
COMMENT ON COLUMN "_correct_venue_places_backup"."entity" IS 'What the row was and what the migration did to it: the table name, followed by deleted, changed or moved';
-- Set comment to column: "row_data" on table: "_correct_venue_places_backup"
COMMENT ON COLUMN "_correct_venue_places_backup"."row_data" IS 'The row before the migration, as to_jsonb of the table row';

-- One-time correction of stored venue places (OpenSpec change
-- correct-venue-places, design D5 and D6). The rows come from a read-only
-- production query of 2026-12-28 (corrections.md of the change) and are listed
-- by id. A statement compares the wrong place id, so a row that changed since
-- is skipped, as is a row that does not exist: the migration runs on any
-- database. Every changed or deleted row is first saved in
-- _correct_venue_places_backup, Venues without coordinates, which the map
-- catalog's terms do not allow to keep.
SET LOCAL lock_timeout = '5s';

-- The lock order of the application is Series, then Event (backend AGENTS.md,
-- "A change that depends on what it read"): every Series and Event this file
-- changes is locked first, before any Venue. A writer that holds a Series and
-- inserts an Event, whose foreign key locks the Venue, is then waited for
-- instead of deadlocking. The ids are the 14 Venues of the merges and the
-- Event that moves.
DO $$
DECLARE
  merged CONSTANT uuid[] := ARRAY[
    '01a10f24-d4d4-70f2-9f97-5e98f76e7d56', '01a05c3a-8f08-7302-87e1-ba8c64955e54',
    '01a27e18-3825-7d00-bb13-f2112c093c6c', '01a19677-20b7-7526-b1de-ea0ee682e983',
    '01a2697b-df95-7f7f-be16-4cbbad91af0f', '01a11b3e-4bc9-72e9-90de-52dd64d5aaa4',
    '01a25934-c9be-7525-8e99-afb131c9da27', '019e3432-881a-73e9-a1b2-e8e8ee3c0598',
    '019e3432-9187-7f1c-9568-68bd22c3ce7c', '01a10f26-5653-7bd7-ae06-74413c3419f1',
    '01a05c45-d5bf-7393-be00-43354e96d31d', '01a05c68-0b7e-7273-aebd-3f11df68d763',
    '01a05c45-d4a4-7df0-a14d-21db926dcdb6', '019e3432-a719-7003-b98c-769452aeed4c'
  ];
  moved CONSTANT uuid := '01a21dce-8134-75d7-8cc2-9375cf51b612';
BEGIN
  PERFORM 1 FROM series WHERE id IN (
    SELECT e.series_id FROM events e WHERE e.venue_id = ANY (merged) OR e.id = moved
  ) ORDER BY id FOR UPDATE;
  PERFORM 1 FROM events WHERE venue_id = ANY (merged) OR id = moved ORDER BY id FOR UPDATE;
END
$$;

-- 15 Venues get the right place and 24 lose their place. Their coordinates are
-- removed; the daily venue-coordinates-refresh run reads new ones.
DO $$
DECLARE
  fix RECORD;
  v venues%ROWTYPE;
  c concert_candidates%ROWTYPE;
BEGIN
  FOR fix IN
    SELECT f.venue::uuid AS venue, f.wrong, f.correct
    FROM (VALUES
      -- 郡山#9
      ('01a2697b-810a-759f-b5b3-0b8794e60ee8', 'EjZGdWt1c2hpbWEgUHJlZmVjdHVyYWwgUmQgOSwgS29yaXlhbWEsIEZ1a3VzaGltYSwgSmFwYW4iLiosChQKEgkz-wplugcgYBEmtSntzyq98RIUChIJk6rAHJkNIGARyzbbcxSRTrI', 'ChIJH-nQ-YZsIGARI5Q9COSqzYI'),
      -- 名古屋CENTRAL
      ('01a21dbb-1293-7895-9100-e0a84d3595fc', 'ChIJr6S4_fx3A2ARwZ1YOhF9p54', 'ChIJSdJNa9BwA2ARb0-9rQfllXw'),
      -- ell.FITS ALL
      ('01a0610f-df87-74b7-9841-ae4989cdb090', 'ChIJvVlMDjJ3A2ARM6GqVrLXltQ', 'ChIJtaGzCDJ3A2ARKJElptGUIvw'),
      -- The Eastern
      ('01a21dce-7589-7d46-99af-0256f12100eb', 'ChIJV4FfHcU28YgR5xBP7BC8hGY', 'ChIJxfws_-sD9YgRrGnn8JpQUx8'),
      -- United Heritage Hall
      ('01a19676-1323-7d1a-8dff-645efa85e094', 'ChIJDava6GbQRIYRaJMFzq7WMhE', 'ChIJ3UlIJwC1RIYRjMAUF-Ye0tQ'),
      -- Veikkaus
      ('01a05c58-51db-7df4-aeb4-e5190beb558b', 'ChIJz55PVOL2jUYR1_apPrVdB0U', 'ChIJg5r-l2AIkkYRLhSXDgAB59A'),
      -- La Clef
      ('01a19684-7ef0-75bf-ad01-0e77db439546', 'ChIJzaSeByVu5kcRtL4twIpmyvs', 'ChIJ41S1GwCJ5kcRBFfCYSu8mb8'),
      -- Salle La Source
      ('01a19684-8218-727b-bef4-2571e8d2728c', 'ChIJL8dqTW-BshIRVi5H2fAWFE4', 'ChIJZa35NDoj90cR0qW3-nQV4LA'),
      -- La Cabane
      ('01a11b3d-65eb-7134-ae96-c3467164e005', 'ChIJDRXBzQ27rhIRaBZyKuiPs5c', 'ChIJQaBtqti7rhIRBNpOPbd5qmU'),
      -- Gullivers
      ('01a21dbd-917a-79b3-8c2d-2df2c2b4d73e', 'ChIJPUvIJgsCe0gRkHmPrE0LHnU', 'ChIJmUsaLrmxe0gRORmvBLWiez8'),
      -- Botaniska Trädgården
      ('01a2360d-2ea9-771c-afe3-f9c35dbcd90a', 'ChIJYzt4IcaXU0YRQ1SWh11S5M4', 'ChIJt0BlOO7LX0YRKgXi-tjjBRg'),
      -- Macon Centreplex Convention Center
      ('01a10f5a-e5d9-70e9-bd79-2ae50b5c4331', 'ChIJKSUTlWv-84gR0qKSzn2nRq8', 'ChIJeSYJD2z-84gRun76kvy-tO0'),
      -- ソウル Seoul / Gonggam Centre
      ('01a05c52-3480-72fa-998f-e10b7bd6fcc4', 'ChIJV4ggIf-jfDUR7FH-8yJhrGs', 'ChIJ_SpbwUCjfDURAJTn98dsoQA'),
      -- Pustervik
      ('01a11b3f-3fff-7894-9591-7ad4f8aed9fb', 'ChIJY2LbvGnzT0YRP623HLnzIws', 'ChIJmTp72GnzT0YRBd2ux6RULak'),
      -- New Century Hall
      ('01a11b3f-455e-7e96-8135-b372439d117a', 'ChIJ-x2pksexe0gRH4j3oCiRLNc', 'ChIJP1BhYgCxe0gRZ1jRxy_cUzE'),
      -- Vienna, Austria
      ('01a12522-26d2-7413-b2ec-a7dfdbe7060c', 'ChIJn8o2UZ4HbUcRRluiUYrlwv0', NULL),
      -- Sofia, Bulgaria
      ('01a12522-2358-7fe1-b19f-28ff7b7ecec0', 'ChIJ9Xsxy4KGqkARYF6_aRKgAAQ', NULL),
      -- Prague, Czech Republic
      ('01a12522-24c2-7428-8b5c-190399f2fdbb', 'ChIJi3lwCZyTC0cRIKgUZg-vAAE', NULL),
      -- Berlin, Germany
      ('01a1a5ce-6c29-7076-bc08-84b6e6348c1a', 'ChIJAVkDPzdOqEcRcDteW0YgIQQ', NULL),
      -- Helsinki, Finland
      ('01a12522-1fb0-799a-a300-d1501c146059', 'ChIJkQYhlscLkkYRY_fiO4S9Ts0', NULL),
      -- London, United Kingdom
      ('01a1a5ce-6b51-7a25-949f-9fc4a81df764', 'ChIJdd4hrwug2EcRmSrV3Vo6llI', NULL),
      -- Athens, Greece
      ('01a12522-21a4-7268-b19e-7b8668bad3f0', 'ChIJ8UNwBh-9oRQR3Y1mdkU1Nic', NULL),
      -- Sneek, Netherlands
      ('01a12522-25e3-7e18-a74f-fb8fa71c2ee6', 'ChIJkfc5_7fxyEcRethraRFaI3U', NULL),
      -- Hoofddorp, Netherlands
      ('01a12522-27b3-773b-b4bc-d2328c94f034', 'ChIJDeaapa_nxUcRgz4JJwaDET8', NULL),
      -- Kraków, Poland
      ('01a12522-1b22-7623-9385-efa2ff322425', 'ChIJ0RhONcBEFkcRv4pHdrW2a7Q', NULL),
      -- Bucharest, Romania
      ('01a12522-20dd-7c1f-bfdb-74fd0fcdd068', 'ChIJw3aJlSb_sUARM24B2-DNqIQ', NULL),
      -- Bucharest
      ('01a1967a-3874-7bc4-9ce7-e406591df57a', 'ChIJT608vzr5sUARKKacfOMyBqw', NULL),
      -- Oradea, Romania
      ('01a12522-2267-73d4-a296-8baf48ebb58e', 'ChIJUyN2aONHRkcRRFNd1oakVRs', NULL),
      -- Oradea
      ('01a1967a-3a60-799c-91ce-d5adba58271c', 'ChIJxy-q7-dHRkcRvsnRtQ2HAFA', NULL),
      -- Luleå, Sweden
      ('01a12522-1c00-774d-bcd0-1599586d2224', 'ChIJZ7jo0hRjf0YRIIaM3gZFAwQ', NULL),
      -- Gothenburg, Sweden – Early Show
      ('01a12522-1d62-7e6f-8eb8-a16c0ec7dd88', 'ChIJH8xmMXbzT0YRvp1ld9EKypw', NULL),
      -- Gothenburg, Sweden – Late Show
      ('01a12522-1eac-7aea-9d4d-95be231db8ee', 'ChIJ-R9TOnDzT0YRWZLrJw2C7_o', NULL),
      -- Gothenburg
      ('01a1967a-36d0-75e1-a49d-63a58f0a8cd4', 'ChIJPwdslmeOT0YRQHwOKXiQAQQ', NULL),
      -- Karlstad, Sweden
      ('01a12522-2873-7beb-8e77-ad2e00b708a4', 'ChIJ9ebr6NizXEYR3arESzNZgQs', NULL),
      -- Liverpool
      ('01a1967a-414d-78e9-93ae-108cd2c6d151', 'ChIJrQ6lI0oge0gR4DNt7Z75DAQ', NULL),
      -- Arnhem
      ('01a273ec-cbb4-7930-9036-ea3d578adb90', 'ChIJcyKbzpG6x0cR18pz-eBaHBY', NULL),
      -- 石狩
      ('019e5e72-d033-798a-9601-9c978b2434d3', 'ChIJs-YD4z5sC18RXjykGw8NQDQ', NULL),
      -- 横浜
      ('01a05c36-05b6-7e60-bb9c-634cbe52e96e', 'ChIJCWW2u-xbGGARAFQoYPaDlgY', NULL),
      -- REDSUN
      ('01a0610f-dca3-7e54-aa88-f346d8746d47', 'ChIJy_10uLc1-F8RuUXvnbQJODM', NULL)
    ) AS f(venue, wrong, correct)
    ORDER BY 1
  LOOP
    SELECT * INTO v FROM venues WHERE id = fix.venue FOR UPDATE;
    IF NOT FOUND OR v.google_place_id IS DISTINCT FROM fix.wrong THEN
      RAISE NOTICE 'skipped venue %: it no longer holds place %', fix.venue, fix.wrong;
      CONTINUE;
    END IF;
    -- One place is one Venue: a Venue that took the right place meanwhile
    -- makes this one a merge, which a later migration does.
    IF fix.correct IS NOT NULL AND EXISTS (SELECT 1 FROM venues o WHERE o.google_place_id = fix.correct) THEN
      RAISE NOTICE 'skipped venue %: another venue holds place %', fix.venue, fix.correct;
      CONTINUE;
    END IF;

    INSERT INTO _correct_venue_places_backup (entity, row_data)
      VALUES ('venues changed', to_jsonb(v) - 'latitude' - 'longitude' - 'coordinates_fetch_time');
    UPDATE venues SET google_place_id = fix.correct, latitude = NULL, longitude = NULL, coordinates_fetch_time = NULL
      WHERE id = fix.venue;

    -- A pending ConcertCandidate that resolved to the wrong place gets the
    -- right one, or none, unless the candidate it would then equal exists.
    FOR c IN SELECT * FROM concert_candidates WHERE resolved_place_id = fix.wrong ORDER BY id FOR UPDATE
    LOOP
      IF EXISTS (
        SELECT 1 FROM concert_candidates o
        WHERE o.id <> c.id AND o.artist_id = c.artist_id AND o.local_date = c.local_date
          AND o.resolved_place_id IS NOT DISTINCT FROM fix.correct
          AND (fix.correct IS NOT NULL OR o.listed_venue_name = c.listed_venue_name)
      ) THEN
        RAISE NOTICE 'skipped concert candidate %: another one holds its new key', c.id;
        CONTINUE;
      END IF;
      INSERT INTO _correct_venue_places_backup (entity, row_data) VALUES ('concert_candidates changed', to_jsonb(c));
      UPDATE concert_candidates SET resolved_place_id = fix.correct WHERE id = c.id;
    END LOOP;
  END LOOP;
END
$$;

-- 7 Venues are merged into the Venue that holds the right place (design D5).
-- Two Events of one date whose start times overlap are one performance
-- (ex_events_identity): the older one is kept, as in
-- 20261227110000_merge_two_venue_duplicates.sql. The other Events move.
DO $$
DECLARE
  pair RECORD;
  source_venue venues%ROWTYPE;
  target_venue venues%ROWTYPE;
  same RECORD;
  kept events%ROWTYPE;
  dropped events%ROWTYPE;
  c concert_candidates%ROWTYPE;
  ids uuid[];
BEGIN
  FOR pair IN
    SELECT p.source::uuid AS source, p.wrong, p.target::uuid AS target
    FROM (VALUES
      -- Terminal 5
      ('01a10f24-d4d4-70f2-9f97-5e98f76e7d56', 'ChIJnxdugVhmwokR2jclWTQno-w', '01a05c3a-8f08-7302-87e1-ba8c64955e54'),
      -- Wind Creek Bethlehem
      ('01a27e18-3825-7d00-bb13-f2112c093c6c', 'ChIJsa80DDo-xIkRRFk7fKkYQT4', '01a19677-20b7-7526-b1de-ea0ee682e983'),
      -- Epic
      ('01a2697b-df95-7f7f-be16-4cbbad91af0f', 'ChIJKw6Yd5O6B4gRUU4Czutfj7I', '01a11b3e-4bc9-72e9-90de-52dd64d5aaa4'),
      -- KINTEX Hall 10
      ('01a25934-c9be-7525-8e99-afb131c9da27', 'ChIJXTXtKS6FfDURQLqnFYreUsA', '019e3432-881a-73e9-a1b2-e8e8ee3c0598'),
      -- 大和ハウス プレミストドーム
      ('019e3432-9187-7f1c-9568-68bd22c3ce7c', 'ChIJvUBeQe8qC18RKJYu01hpijE', '01a10f26-5653-7bd7-ae06-74413c3419f1'),
      -- エコパアリーナ
      ('01a05c45-d5bf-7393-be00-43354e96d31d', 'ChIJTdUP5m76GmARUZYVrelZQNU', '01a05c68-0b7e-7273-aebd-3f11df68d763'),
      -- クロコくんホール(旧日本ガイシホール)
      ('01a05c45-d4a4-7df0-a14d-21db926dcdb6', 'ChIJkWJj_Yp7A2ARDCbVxIL-Xg4', '019e3432-a719-7003-b98c-769452aeed4c')
    ) AS p(source, wrong, target)
    ORDER BY 1
  LOOP
    -- An Event inserted at either Venue meanwhile waits on its foreign key.
    PERFORM 1 FROM venues WHERE id IN (pair.source, pair.target) ORDER BY id FOR UPDATE;
    SELECT * INTO source_venue FROM venues WHERE id = pair.source;
    IF NOT FOUND OR source_venue.google_place_id IS DISTINCT FROM pair.wrong THEN
      RAISE NOTICE 'skipped merge of venue %: it no longer holds place %', pair.source, pair.wrong;
      CONTINUE;
    END IF;
    SELECT * INTO target_venue FROM venues WHERE id = pair.target;
    IF NOT FOUND OR target_venue.google_place_id IS NULL THEN
      RAISE NOTICE 'skipped merge of venue %: venue % no longer holds a place', pair.source, pair.target;
      CONTINUE;
    END IF;
    -- Events stored since the first locks are locked too, before they are read.
    PERFORM 1 FROM events WHERE venue_id IN (pair.source, pair.target) ORDER BY id FOR UPDATE;

    -- Leave the pair to a person when it is not clear which Events are one
    -- performance, or when one of them is more than a discovered Event.
    IF EXISTS (
      SELECT 1 FROM events s JOIN events t
        ON t.venue_id = pair.target AND t.local_event_date = s.local_event_date
        AND (s.local_start_time IS NULL OR t.local_start_time IS NULL OR s.local_start_time = t.local_start_time)
      WHERE s.venue_id = pair.source AND (
        s.draft_series_id IS NOT NULL OR s.publish_state IS NOT NULL
        OR t.draft_series_id IS NOT NULL OR t.publish_state IS NOT NULL
        OR EXISTS (SELECT 1 FROM ticket_stocks k WHERE k.event_id IN (s.id, t.id))
        OR (SELECT count(*) FROM events o WHERE o.venue_id = pair.target AND o.local_event_date = s.local_event_date
              AND (s.local_start_time IS NULL OR o.local_start_time IS NULL OR s.local_start_time = o.local_start_time)) > 1
        OR (SELECT count(*) FROM events o WHERE o.venue_id = pair.source AND o.local_event_date = t.local_event_date
              AND (t.local_start_time IS NULL OR o.local_start_time IS NULL OR t.local_start_time = o.local_start_time)) > 1
        -- The newer Event must not be the last one of a discovered Series with
        -- a ticket sale, which no fan could then find.
        OR EXISTS (
          SELECT 1 FROM events d JOIN series r ON r.id = d.series_id AND r.organizer_id IS NULL
          WHERE d.id = GREATEST(s.id, t.id)
            AND EXISTS (SELECT 1 FROM ticket_sales ts WHERE ts.series_id = d.series_id)
            AND NOT EXISTS (SELECT 1 FROM events o WHERE o.series_id = d.series_id AND o.id <> d.id)
        )
      )
    ) THEN
      RAISE NOTICE 'skipped merge of venue %: its events need a person', pair.source;
      CONTINUE;
    END IF;

    INSERT INTO _correct_venue_places_backup (entity, row_data) VALUES
      ('venues deleted', to_jsonb(source_venue) - 'latitude' - 'longitude' - 'coordinates_fetch_time'),
      ('venues changed', to_jsonb(target_venue) - 'latitude' - 'longitude' - 'coordinates_fetch_time');

    FOR same IN
      SELECT LEAST(s.id, t.id) AS kept, GREATEST(s.id, t.id) AS dropped
      FROM events s JOIN events t
        ON t.venue_id = pair.target AND t.local_event_date = s.local_event_date
        AND (s.local_start_time IS NULL OR t.local_start_time IS NULL OR s.local_start_time = t.local_start_time)
      WHERE s.venue_id = pair.source
      ORDER BY 1
    LOOP
      ids := ARRAY[same.kept, same.dropped];
      SELECT * INTO kept FROM events WHERE id = same.kept;
      SELECT * INTO dropped FROM events WHERE id = same.dropped;
      INSERT INTO _correct_venue_places_backup (entity, row_data) VALUES
        ('events changed', to_jsonb(kept)), ('events deleted', to_jsonb(dropped));
      INSERT INTO _correct_venue_places_backup (entity, row_data)
        SELECT 'concert_artists ' || CASE WHEN ca.event_id = same.kept THEN 'changed' ELSE 'deleted' END, to_jsonb(ca)
        FROM concert_artists ca WHERE ca.event_id = ANY (ids);
      INSERT INTO _correct_venue_places_backup (entity, row_data)
        SELECT 'ticket_journeys ' || CASE WHEN tj.event_id = same.kept THEN 'changed' ELSE 'deleted' END, to_jsonb(tj)
        FROM ticket_journeys tj WHERE tj.event_id = ANY (ids);
      INSERT INTO _correct_venue_places_backup (entity, row_data)
        SELECT 'ticket_sale_events ' || CASE WHEN tse.event_id = same.kept THEN 'changed' ELSE 'deleted' END, to_jsonb(tse)
        FROM ticket_sale_events tse WHERE tse.event_id = ANY (ids);

      INSERT INTO concerts (event_id) VALUES (same.kept) ON CONFLICT DO NOTHING;
      INSERT INTO concert_artists (event_id, artist_id)
        SELECT same.kept, ca.artist_id FROM concert_artists ca WHERE ca.event_id = same.dropped
        ON CONFLICT DO NOTHING;
      -- A fan's journey for the kept Event wins.
      INSERT INTO ticket_journeys (user_id, event_id, status, status_set_by)
        SELECT tj.user_id, same.kept, tj.status, tj.status_set_by FROM ticket_journeys tj WHERE tj.event_id = same.dropped
        ON CONFLICT (user_id, event_id) DO NOTHING;
      INSERT INTO ticket_sale_events (ticket_sale_id, event_id)
        SELECT tse.ticket_sale_id, same.kept FROM ticket_sale_events tse
        JOIN ticket_sales ts ON ts.id = tse.ticket_sale_id
        WHERE tse.event_id = same.dropped AND (ts.find_time IS NULL OR ts.series_id = kept.series_id)
        ON CONFLICT DO NOTHING;
      -- The dropped Event goes before the kept one takes its details, so the
      -- two never hold one slot at once. Its links cascade with it.
      DELETE FROM events WHERE id = same.dropped;
      UPDATE events t SET
        local_start_time = COALESCE(t.local_start_time, dropped.local_start_time),
        local_open_time = COALESCE(t.local_open_time, dropped.local_open_time),
        other_listed_venue_names = t.other_listed_venue_names || ARRAY(
          SELECT DISTINCT n FROM unnest(dropped.listed_venue_name || dropped.other_listed_venue_names) AS n
          WHERE n IS DISTINCT FROM t.listed_venue_name AND NOT n = ANY (t.other_listed_venue_names)
        )
      WHERE t.id = same.kept;
    END LOOP;

    INSERT INTO _correct_venue_places_backup (entity, row_data)
      SELECT 'events moved', to_jsonb(e) FROM events e WHERE e.venue_id = pair.source;
    UPDATE events SET venue_id = pair.target WHERE venue_id = pair.source;

    UPDATE venues t SET other_listed_venue_names = t.other_listed_venue_names || ARRAY(
      SELECT DISTINCT n FROM unnest(source_venue.listed_venue_name || source_venue.other_listed_venue_names) AS n
      WHERE n IS NOT NULL AND n IS DISTINCT FROM t.listed_venue_name AND NOT n = ANY (t.other_listed_venue_names)
    )
    WHERE t.id = pair.target;

    FOR c IN SELECT * FROM concert_candidates WHERE resolved_place_id = pair.wrong ORDER BY id FOR UPDATE
    LOOP
      IF EXISTS (
        SELECT 1 FROM concert_candidates o
        WHERE o.id <> c.id AND o.artist_id = c.artist_id AND o.local_date = c.local_date
          AND o.resolved_place_id = target_venue.google_place_id
      ) THEN
        RAISE NOTICE 'skipped concert candidate %: another one holds its new key', c.id;
        CONTINUE;
      END IF;
      INSERT INTO _correct_venue_places_backup (entity, row_data) VALUES ('concert_candidates changed', to_jsonb(c));
      UPDATE concert_candidates SET resolved_place_id = target_venue.google_place_id WHERE id = c.id;
    END LOOP;

    -- events.venue_id is the only foreign key to venues and it cascades, so
    -- the Venue goes last, when no Event is left at it.
    DELETE FROM venues WHERE id = pair.source;
  END LOOP;
END
$$;

-- One Event listed as "House of Blues" takes place in Dallas and moves from the
-- Venue of the Houston hall of that name to the Venue of the Dallas building.
DO $$
DECLARE
  moved events%ROWTYPE;
  from_venue CONSTANT uuid := '01a21dce-733c-7456-8099-bac034cc826c';
  to_venue CONSTANT uuid := '01a05c5c-6c94-7394-9e44-412650e79b7c';
BEGIN
  SELECT * INTO moved FROM events WHERE id = '01a21dce-8134-75d7-8cc2-9375cf51b612' FOR UPDATE;
  IF NOT FOUND OR moved.venue_id <> from_venue THEN
    RAISE NOTICE 'skipped the event move: the event is no longer at venue %', from_venue;
    RETURN;
  END IF;
  PERFORM 1 FROM venues WHERE id = to_venue FOR UPDATE;
  IF NOT FOUND OR EXISTS (
    SELECT 1 FROM events o WHERE o.venue_id = to_venue AND o.local_event_date = moved.local_event_date
      AND (moved.local_start_time IS NULL OR o.local_start_time IS NULL OR o.local_start_time = moved.local_start_time)
  ) THEN
    RAISE NOTICE 'skipped the event move: venue % is gone or already has an event at that time', to_venue;
    RETURN;
  END IF;
  INSERT INTO _correct_venue_places_backup (entity, row_data) VALUES ('events moved', to_jsonb(moved));
  UPDATE events SET venue_id = to_venue WHERE id = moved.id;
END
$$;

-- Set comment to table: "_correct_venue_places_backup"
COMMENT ON TABLE "_correct_venue_places_backup" IS 'Rollback snapshot of the one-time corrections of stored venues (correct-venue-places D6, keep-one-venue-per-hall decision 4): every row such a migration deleted or changed, as it was before, venues without their coordinates. No code reads it';
-- Set comment to column: "listed_venue_name" on table: "venues"
COMMENT ON COLUMN "venues"."listed_venue_name" IS 'The name as first listed by a source or Organizer, normalized; the venue is found by it in its admin area, which avoids redundant Places API calls';
-- Set comment to index: "idx_venues_listed_name_admin_area" on table: "venues"
COMMENT ON INDEX "idx_venues_listed_name_admin_area" IS 'One venue per exact listed venue name and admin area; VenueRepository.Create also looks for the same listed venue under a lock of the admin area';

-- One-time merge of eight halls that are stored as two Venues each, and
-- correction of the CJK radicals in stored names (OpenSpec change
-- keep-one-venue-per-hall, design decisions 3 and 4). The pairs were read from
-- production on 2026-12-29 and are listed by id with the place id each Venue
-- held, or none. A pair that changed since is skipped, as is a row that does
-- not exist: the migration runs on any database. Every changed or deleted row
-- is first saved in _correct_venue_places_backup, Venues without coordinates,
-- which the map catalog's terms do not allow to keep.
SET LOCAL lock_timeout = '5s';

-- Nothing else writes these tables until the file commits, so a row read here
-- cannot change, and no row can appear between the statements. Reads go on.
-- Writers lock these tables in different orders (an approval takes the
-- ConcertCandidate before the Series, a Series delete the other way round), so
-- no order of one waiting LOCK is free of deadlocks. The file takes all of
-- them at once or none: while it waits for writers it holds nothing.
DO $$
BEGIN
  FOR attempt IN 1..100 LOOP
    BEGIN
      LOCK TABLE series, ticket_journeys, events, venues, concert_candidates IN EXCLUSIVE MODE NOWAIT;
      RETURN;
    EXCEPTION WHEN lock_not_available THEN
      -- Leaving this block releases the locks it took.
      PERFORM pg_sleep(0.1);
    END;
  END LOOP;
  RAISE EXCEPTION 'could not lock the tables: writers kept them busy' USING ERRCODE = 'lock_not_available';
END
$$;

-- The Venue with more Events stays (with equal numbers the older one), and the
-- names of the other become its other listed venue names. Two Events of one
-- date whose start times overlap are one performance (ex_events_identity): the
-- older one is kept and takes the times only the other knows.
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
    SELECT p.source::uuid AS source, p.source_place, p.target::uuid AS target, p.target_place
    FROM (VALUES
      -- SGC HALL ARIAKE <- SGCホール有明
      ('019e7d45-7871-7e86-b31a-e6be29943af2', 'ChIJ_4bHIQCJGGARx84HZPBrK9Q', '019e3432-cad4-7f31-8f53-8239ca4def13', 'ChIJWcR0LACJGGARROKMuBq9V1A'),
      -- 新潟 LOTS <- Niigata LOTS
      ('019e3a6a-bbec-79de-b61d-b7f2bf04540e', 'ChIJgVheFJbJ9F8R51o1EbmSAt0', '019e782d-6b91-7a1d-9eb3-2a08d9753300', 'ChIJO1heFJbJ9F8RS1o_iisiak4'),
      -- Niterra日本特殊陶業市民会館 フォレストホール <- the same name with a radical
      ('01a10f32-313c-70bc-853d-603c29c5b490', 'ChIJs1wJR013A2AR4JKEBgLg9VI', '019e3432-ca0c-7481-989a-625eb9cfbc23', 'ChIJs5HosIx3A2ARdnz-dMuu9Mo'),
      -- 金沢vanvan V4 <- vanvanV4
      ('01a05c39-59ff-7387-b2d1-8fc488d080a8', 'ChIJCahtbnQ0-F8R9oe4MXglfYE', '01a005f1-9cf9-7610-a8d0-fd2791deb950', 'ChIJh48SbnQ0-F8RAzunDde7nqo'),
      -- 大分iichikoグランシアタ <- iichikoグランシアタ
      ('01a15368-44ec-7580-8810-8d190bdeede7', 'ChIJD0LGVH2fRjURcoSPvop1PLA', '01a05c89-d4be-7120-99b9-051408657256', 'ChIJh8QSUX2fRjURvGCCSNQnQiA'),
      -- 岡山 IMAGE <- livehouse IMAGE
      ('01a287b5-a333-754e-9442-1680ebfb53a8', 'ChIJo9egTzEGVDURPFjnmKTPthc', '01a16b68-0179-78fa-a773-33bb7447648c', 'ChIJeUPZTzEGVDURD6EownIs0bA'),
      -- Coliseo GNP Seguros - Zapopan <- Kygo @ Coliseo GNP Seguros - Zapopan
      ('01a26190-ee78-74df-b73e-265683cd91b9', 'ChIJWYwgNQCvKIQRHbfHlzB8pWM', '01a19678-3c44-7e8e-8349-0a053338fbb9', 'ChIJe9WJIfCuKIQRCDnKc22Z2U0'),
      -- BLUE SHELL <- Blue Shell
      ('01a1251d-e9ed-7bad-8782-0eaca65e2807', NULL, '01a05c5c-6e60-764d-b1a2-8fa0cc3c7252', NULL)
    ) AS p(source, source_place, target, target_place)
    ORDER BY 1
  LOOP
    SELECT * INTO source_venue FROM venues WHERE id = pair.source;
    IF NOT FOUND OR source_venue.google_place_id IS DISTINCT FROM pair.source_place THEN
      RAISE NOTICE 'skipped merge of venue %: it is gone or its place changed', pair.source;
      CONTINUE;
    END IF;
    SELECT * INTO target_venue FROM venues WHERE id = pair.target;
    IF NOT FOUND OR target_venue.google_place_id IS DISTINCT FROM pair.target_place THEN
      RAISE NOTICE 'skipped merge of venue %: venue % is gone or its place changed', pair.source, pair.target;
      CONTINUE;
    END IF;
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

    FOR c IN SELECT * FROM concert_candidates WHERE resolved_place_id = pair.source_place ORDER BY id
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

-- CJK radicals in the stored names become the ideographs Unicode gives as
-- their equivalents (EquivalentUnifiedIdeograph.txt 18.0.0, the table of
-- internal/entity/cjk_radical.go), as NormalizeVenueName now reads them. A name
-- that equals its Venue's or Event's own afterwards leaves the other listed
-- names. A RejectedConcert is never changed once written.
DO $$
DECLARE
  radicals CONSTANT text := E'\u2E81\u2E82\u2E83\u2E84\u2E85\u2E86\u2E87\u2E88\u2E89\u2E8A\u2E8B\u2E8C\u2E8D\u2E8E\u2E8F\u2E90\u2E91\u2E92\u2E93\u2E94\u2E95\u2E96\u2E97\u2E98\u2E99\u2E9B\u2E9C\u2E9D\u2E9E\u2E9F\u2EA0\u2EA1\u2EA2\u2EA3\u2EA4\u2EA5\u2EA6\u2EA7\u2EA8\u2EA9\u2EAA\u2EAB\u2EAC\u2EAD\u2EAE\u2EAF\u2EB0\u2EB1\u2EB2\u2EB3\u2EB4\u2EB5\u2EB6\u2EB7\u2EB8\u2EB9\u2EBA\u2EBB\u2EBC\u2EBD\u2EBE\u2EBF\u2EC0\u2EC1\u2EC2\u2EC3\u2EC4\u2EC5\u2EC6\u2EC7\u2EC8\u2EC9\u2ECA\u2ECB\u2ECC\u2ECD\u2ECE\u2ECF\u2ED0\u2ED1\u2ED2\u2ED3\u2ED4\u2ED5\u2ED6\u2ED7\u2ED8\u2ED9\u2EDA\u2EDB\u2EDC\u2EDD\u2EDE\u2EDF\u2EE0\u2EE1\u2EE2\u2EE3\u2EE4\u2EE5\u2EE6\u2EE7\u2EE8\u2EE9\u2EEA\u2EEB\u2EEC\u2EED\u2EEE\u2EEF\u2EF0\u2EF1\u2EF2\u2EF3\u2F00\u2F01\u2F02\u2F03\u2F04\u2F05\u2F06\u2F07\u2F08\u2F09\u2F0A\u2F0B\u2F0C\u2F0D\u2F0E\u2F0F\u2F10\u2F11\u2F12\u2F13\u2F14\u2F15\u2F16\u2F17\u2F18\u2F19\u2F1A\u2F1B\u2F1C\u2F1D\u2F1E\u2F1F\u2F20\u2F21\u2F22\u2F23\u2F24\u2F25\u2F26\u2F27\u2F28\u2F29\u2F2A\u2F2B\u2F2C\u2F2D\u2F2E\u2F2F\u2F30\u2F31\u2F32\u2F33\u2F34\u2F35\u2F36\u2F37\u2F38\u2F39\u2F3A\u2F3B\u2F3C\u2F3D\u2F3E\u2F3F\u2F40\u2F41\u2F42\u2F43\u2F44\u2F45\u2F46\u2F47\u2F48\u2F49\u2F4A\u2F4B\u2F4C\u2F4D\u2F4E\u2F4F\u2F50\u2F51\u2F52\u2F53\u2F54\u2F55\u2F56\u2F57\u2F58\u2F59\u2F5A\u2F5B\u2F5C\u2F5D\u2F5E\u2F5F\u2F60\u2F61\u2F62\u2F63\u2F64\u2F65\u2F66\u2F67\u2F68\u2F69\u2F6A\u2F6B\u2F6C\u2F6D\u2F6E\u2F6F\u2F70\u2F71\u2F72\u2F73\u2F74\u2F75\u2F76\u2F77\u2F78\u2F79\u2F7A\u2F7B\u2F7C\u2F7D\u2F7E\u2F7F\u2F80\u2F81\u2F82\u2F83\u2F84\u2F85\u2F86\u2F87\u2F88\u2F89\u2F8A\u2F8B\u2F8C\u2F8D\u2F8E\u2F8F\u2F90\u2F91\u2F92\u2F93\u2F94\u2F95\u2F96\u2F97\u2F98\u2F99\u2F9A\u2F9B\u2F9C\u2F9D\u2F9E\u2F9F\u2FA0\u2FA1\u2FA2\u2FA3\u2FA4\u2FA5\u2FA6\u2FA7\u2FA8\u2FA9\u2FAA\u2FAB\u2FAC\u2FAD\u2FAE\u2FAF\u2FB0\u2FB1\u2FB2\u2FB3\u2FB4\u2FB5\u2FB6\u2FB7\u2FB8\u2FB9\u2FBA\u2FBB\u2FBC\u2FBD\u2FBE\u2FBF\u2FC0\u2FC1\u2FC2\u2FC3\u2FC4\u2FC5\u2FC6\u2FC7\u2FC8\u2FC9\u2FCA\u2FCB\u2FCC\u2FCD\u2FCE\u2FCF\u2FD0\u2FD1\u2FD2\u2FD3\u2FD4\u2FD5';
  ideographs CONSTANT text := E'\u5382\u4E5B\u4E5A\u4E59\u4EBB\u5182\U00020628\u5200\u5202\u535C\u353E\u5C0F\u5C0F\u5140\u5C23\u5C22\U00021BC2\u5DF3\u5E7A\u5F51\U0002B739\u5FC4\u5FC3\u624C\u6535\u65E1\u65E5\u6708\u6B7A\u6BCD\u6C11\u6C35\u6C3A\u706C\u722B\u722B\u4E2C\u725B\u72AD\u738B\U00024D14\u76EE\u793A\u793B\U00025AD7\u7CF9\u7E9F\u7F53\u7F52\u34C1\u5197\U0002626B\u7F8A\U0002634C\U0002634B\u8002\u8080\u807F\u8089\U00026951\u8279\u8279\u8279\u864E\u8864\u8980\u897F\u89C1\u89D2\U000278B2\u8BA0\u8D1D\U00027FB7\u8F66\u8FB6\u8FB6\u8FB6\u9091\u9485\u9577\u9578\u957F\u95E8\U00028E0F\u961D\u96E8\u9752\u97E6\u9875\u98CE\u98DE\u98DF\U0002967F\u98E0\u9963\U00029810\u9A6C\u9AA8\u9B3C\u9C7C\u9E1F\u5364\u9EA6\u9EC4\u9EFE\u6589\u9F50\u6B6F\u9F7F\u7ADC\u9F99\u9F9C\u4E80\u9F9F\u4E00\u4E28\u4E36\u4E3F\u4E59\u4E85\u4E8C\u4EA0\u4EBA\u513F\u5165\u516B\u5182\u5196\u51AB\u51E0\u51F5\u5200\u529B\u52F9\u5315\u531A\u5338\u5341\u535C\u5369\u5382\u53B6\u53C8\u53E3\u56D7\u571F\u58EB\u5902\u590A\u5915\u5927\u5973\u5B50\u5B80\u5BF8\u5C0F\u5C22\u5C38\u5C6E\u5C71\u5DDB\u5DE5\u5DF1\u5DFE\u5E72\u5E7A\u5E7F\u5EF4\u5EFE\u5F0B\u5F13\u5F50\u5F61\u5F73\u5FC3\u6208\u6236\u624B\u652F\u6534\u6587\u6597\u65A4\u65B9\u65E0\u65E5\u66F0\u6708\u6728\u6B20\u6B62\u6B79\u6BB3\u6BCB\u6BD4\u6BDB\u6C0F\u6C14\u6C34\u706B\u722A\u7236\u723B\u723F\u7247\u7259\u725B\u72AC\u7384\u7389\u74DC\u74E6\u7518\u751F\u7528\u7530\u758B\u7592\u7676\u767D\u76AE\u76BF\u76EE\u77DB\u77E2\u77F3\u793A\u79B8\u79BE\u7A74\u7ACB\u7AF9\u7C73\u7CF8\u7F36\u7F51\u7F8A\u7FBD\u8001\u800C\u8012\u8033\u807F\u8089\u81E3\u81EA\u81F3\u81FC\u820C\u821B\u821F\u826E\u8272\u8278\u864D\u866B\u8840\u884C\u8863\u897E\u898B\u89D2\u8A00\u8C37\u8C46\u8C55\u8C78\u8C9D\u8D64\u8D70\u8DB3\u8EAB\u8ECA\u8F9B\u8FB0\u8FB5\u9091\u9149\u91C6\u91CC\u91D1\u9577\u9580\u961C\u96B6\u96B9\u96E8\u9751\u975E\u9762\u9769\u97CB\u97ED\u97F3\u9801\u98A8\u98DB\u98DF\u9996\u9999\u99AC\u9AA8\u9AD8\u9ADF\u9B25\u9B2F\u9B32\u9B3C\u9B5A\u9CE5\u9E75\u9E7F\u9EA5\u9EBB\u9EC3\u9ECD\u9ED1\u9EF9\u9EFD\u9F0E\u9F13\u9F20\u9F3B\u9F4A\u9F52\u9F8D\u9F9C\u9FA0';
  pattern CONSTANT text := '[' || radicals || ']';
  v venues%ROWTYPE;
  e events%ROWTYPE;
  c concert_candidates%ROWTYPE;
  twin concert_candidates%ROWTYPE;
  new_listed text;
  new_others text[];
BEGIN
  FOR v IN
    SELECT * FROM venues
    WHERE concat(name, listed_venue_name, array_to_string(other_listed_venue_names, ' ')) ~ pattern
    ORDER BY id
  LOOP
    new_listed := translate(v.listed_venue_name, radicals, ideographs);
    IF new_listed IS DISTINCT FROM v.listed_venue_name AND EXISTS (
      SELECT 1 FROM venues o WHERE o.id <> v.id AND o.admin_area = v.admin_area AND o.listed_venue_name = new_listed
    ) THEN
      RAISE NOTICE 'skipped venue %: another venue of its area is listed under the new name', v.id;
      CONTINUE;
    END IF;
    new_others := ARRAY(
      SELECT n FROM (
        SELECT translate(o.n, radicals, ideographs) AS n, o.i
        FROM unnest(v.other_listed_venue_names) WITH ORDINALITY AS o(n, i)
      ) AS t
      WHERE n IS DISTINCT FROM new_listed
      GROUP BY n ORDER BY min(i)
    );
    INSERT INTO _correct_venue_places_backup (entity, row_data)
      VALUES ('venues changed', to_jsonb(v) - 'latitude' - 'longitude' - 'coordinates_fetch_time');
    UPDATE venues SET name = translate(v.name, radicals, ideographs), listed_venue_name = new_listed, other_listed_venue_names = new_others
      WHERE id = v.id;
  END LOOP;

  FOR e IN
    SELECT * FROM events
    WHERE concat(listed_venue_name, array_to_string(other_listed_venue_names, ' '), draft_listed_venue_name) ~ pattern
    ORDER BY id
  LOOP
    new_listed := translate(e.listed_venue_name, radicals, ideographs);
    new_others := ARRAY(
      SELECT n FROM (
        SELECT translate(o.n, radicals, ideographs) AS n, o.i
        FROM unnest(e.other_listed_venue_names) WITH ORDINALITY AS o(n, i)
      ) AS t
      WHERE n IS DISTINCT FROM new_listed
      GROUP BY n ORDER BY min(i)
    );
    INSERT INTO _correct_venue_places_backup (entity, row_data) VALUES ('events changed', to_jsonb(e));
    UPDATE events SET listed_venue_name = new_listed, other_listed_venue_names = new_others,
      draft_listed_venue_name = translate(e.draft_listed_venue_name, radicals, ideographs)
      WHERE id = e.id;
  END LOOP;

  -- A ConcertCandidate without a place is identified by its exact name. A
  -- discovery since the release may have staged the same concert again under
  -- the new name: the later discovery's is kept.
  FOR c IN SELECT * FROM concert_candidates WHERE listed_venue_name ~ pattern ORDER BY id
  LOOP
    new_listed := translate(c.listed_venue_name, radicals, ideographs);
    IF c.resolved_place_id IS NULL THEN
      SELECT * INTO twin FROM concert_candidates o
        WHERE o.id <> c.id AND o.artist_id = c.artist_id AND o.local_date = c.local_date
          AND o.resolved_place_id IS NULL AND o.listed_venue_name = new_listed;
      IF FOUND THEN
        IF twin.id > c.id THEN
          INSERT INTO _correct_venue_places_backup (entity, row_data) VALUES ('concert_candidates deleted', to_jsonb(c));
          DELETE FROM concert_candidates WHERE id = c.id;
          CONTINUE;
        END IF;
        INSERT INTO _correct_venue_places_backup (entity, row_data) VALUES ('concert_candidates deleted', to_jsonb(twin));
        DELETE FROM concert_candidates WHERE id = twin.id;
      END IF;
    END IF;
    INSERT INTO _correct_venue_places_backup (entity, row_data) VALUES ('concert_candidates changed', to_jsonb(c));
    UPDATE concert_candidates SET listed_venue_name = new_listed WHERE id = c.id;
  END LOOP;
END
$$;

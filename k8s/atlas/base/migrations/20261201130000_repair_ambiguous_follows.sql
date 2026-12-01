-- Repair the two follows made before namesake choice existed that sit on an Ambiguous artist, so their followers
-- are not left on an artist that name search now offers for a choice (choose-namesake-at-follow, design D6).
-- Each was decided from history, not guessed:
--   * Ado (019e3029-...): the follower's 10 linked concerts are the Japanese vocalist's, so the artist is the
--     recorded namesake e134b52f-... (日本の女性歌手). No other artist holds that MBID. It is set the way
--     UpdateMBID replaces an MBID: the MBID, name and status, cleared candidates, fanart, its sync time and the
--     official-site check time, and the official site of the replaced MBID dropped. listening_mbid stays, as the
--     Last.fm page identity.
--   * Redman (01a0147a-...): the follower follows US hip-hop artists only, and the artist's own MBID
--     1f1f6737-... is the US rapper, the first recorded namesake. Only the status changes, as UpdateMBID does for
--     an MBID that is already the right one.
-- Each statement names the id and the MBID the artist had when it was read, so an artist changed since is left
-- alone; the Ado statement also leaves it when another artist has taken the MBID.
-- The name and activity flag are the namesake's as recorded in the candidates ("Ado", activity not ended), which is
-- what the artist row already holds; known_names stays {ado}, the normalized name (the candidates record no aliases).
-- The official site is deleted in the same statement as the UPDATE, only for a row the UPDATE changed.
WITH repaired AS (
  UPDATE "artists"
  SET "mbid" = 'e134b52f-2e9e-4734-9bc3-bea9648d1fa1',
      "name" = 'Ado',
      "activity_ended" = false,
      "mbid_status" = 'verified',
      "mbid_candidates" = NULL,
      "fanart" = NULL,
      "fanart_sync_time" = NULL,
      "official_site_check_time" = NULL
  WHERE "id" = '019e3029-8044-761c-80f7-03302b865e72'
    AND "mbid" = 'ca195d97-30d9-4870-8a52-7fd3c2e175c3'
    AND "mbid_status" = 'ambiguous'
    AND NOT EXISTS (
      SELECT 1 FROM "artists" other
      WHERE other."id" <> '019e3029-8044-761c-80f7-03302b865e72'
        AND 'e134b52f-2e9e-4734-9bc3-bea9648d1fa1' IN (other."mbid", other."listening_mbid")
    )
  RETURNING "id"
)
DELETE FROM "artist_official_site" WHERE "artist_id" IN (SELECT "id" FROM repaired);
UPDATE "artists"
SET "mbid_status" = 'verified', "mbid_candidates" = NULL
WHERE "id" = '01a0147a-e70c-76bf-a5ce-0f0f8043aa89'
  AND "mbid" = '1f1f6737-b930-46fc-8d25-110bb99f7490'
  AND "mbid_status" = 'ambiguous';

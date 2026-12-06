-- Give every registered artist the aliases the catalog copy records for it. The search reads the partial matches of
-- registered artists from app.artists.known_names, but only the daily refresh slot of an artist (every 30 days) stores
-- its aliases there; until then it holds its name alone, and a registered artist would be found by an alias only
-- through the exact and prefix matches. The names are normalized as in 20261128133546_add_artist_known_names.sql
-- (katakana is not folded: the search folds at read time), listed once, the artist's own names first.
UPDATE "artists" AS a SET "known_names" = (
    SELECT array_agg(d."n" ORDER BY d."first")
    FROM (
        SELECT s."n", min(s."ord") AS "first"
        FROM (
            SELECT k."n", k."ord"::BIGINT AS "ord" FROM unnest(a."known_names") WITH ORDINALITY AS k("n", "ord")
            UNION ALL
            SELECT lower(btrim(regexp_replace(normalize(al."name", NFKC), '\s+', ' ', 'g'))), 1000000 + al."position"::BIGINT
            FROM musicbrainz.artist_aliases AS al
            WHERE al."mbid" = a."mbid"
        ) AS s
        WHERE s."n" <> ''
        GROUP BY s."n"
    ) AS d
)
WHERE a."mbid" IS NOT NULL
    AND EXISTS (SELECT 1 FROM musicbrainz.artist_aliases AS al WHERE al."mbid" = a."mbid");

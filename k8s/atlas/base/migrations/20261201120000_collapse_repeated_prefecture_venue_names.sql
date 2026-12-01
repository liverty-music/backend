-- Correct the venue names stored with a repeated prefecture label (OpenSpec change
-- refine-fan-web-screens-and-venue-names, design decision 7). A source printed the area label before a venue
-- name that starts with the same word ("宮城 宮城 セキスイハイムスーパーアリーナ", "大阪 大阪城ホール"), and
-- NormalizeVenueName now keeps the label once. The stored names are corrected to what it gives today, so a
-- rediscovery of the same show keys the same as the stored row (ListedVenueKey).
--
-- The pattern is the Go rule written with a back-reference: one of the 47 prefecture names of
-- japanesePrefectureBases (internal/entity/venue_normalize.go), with or without 都/道/府/県, a space, any further
-- copies of the same label, and the same name again; everything before the last copy is removed. Every statement
-- is guarded by the pattern, so a second run changes nothing. Stored names are already normalized (one ASCII
-- space), so the pattern needs no other whitespace.
-- NormalizeVenueName also strips a "〈prefecture〉・" prefix that the collapse exposes ("宮城 宮城・X" gives "X");
-- this migration does not, because no stored name has that shape: the 8 prod rows the count found are all
-- "〈prefecture〉 〈prefecture〉〈venue〉" with no middle dot.
--
-- venues.listed_venue_name (unique with admin_area) and concert_candidates.listed_venue_name (unique with the
-- artist and date while resolved_place_id is NULL) skip a row whose corrected name already exists, and of two rows
-- that would correct to the same name only the one with the lower id is corrected; a skipped row stays as it is.
-- events.listed_venue_name and venues.name have no such index and are always corrected. The read-only count on prod
-- before this migration found 8 events.listed_venue_name rows and nothing in the other columns, with no collision.

-- events.other_listed_venue_names first, while listed_venue_name still holds the old name: each element is
-- rewritten in place, keeping the order, and an element equal to an earlier one or to the event's own corrected
-- listed name is dropped.
UPDATE "events" AS e
SET "other_listed_venue_names" = COALESCE((
  SELECT array_agg(d.name ORDER BY d.ord)
  FROM (
    SELECT n.name, min(u.ord) AS ord
    FROM unnest(e."other_listed_venue_names") WITH ORDINALITY AS u(name, ord)
    CROSS JOIN LATERAL (SELECT regexp_replace(u.name, '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1', '\1') AS name) AS n
    GROUP BY n.name
  ) AS d
  WHERE d.name IS DISTINCT FROM regexp_replace(e."listed_venue_name", '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1', '\1')
), '{}')
WHERE EXISTS (SELECT 1 FROM unnest(e."other_listed_venue_names") AS o(name) WHERE o.name ~ '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1')
   OR (e."listed_venue_name" ~ '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1'
       AND regexp_replace(e."listed_venue_name", '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1', '\1') = ANY (e."other_listed_venue_names"));

UPDATE "events"
SET "listed_venue_name" = regexp_replace("listed_venue_name", '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1', '\1')
WHERE "listed_venue_name" ~ '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1';

UPDATE "venues"
SET "name" = regexp_replace("name", '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1', '\1')
WHERE "name" ~ '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1';

UPDATE "venues" AS v
SET "listed_venue_name" = regexp_replace(v."listed_venue_name", '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1', '\1')
WHERE v."listed_venue_name" ~ '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1'
  AND NOT EXISTS (
    SELECT 1 FROM "venues" AS w
    WHERE w."admin_area" = v."admin_area"
      AND (w."listed_venue_name" = regexp_replace(v."listed_venue_name", '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1', '\1')
           OR (w."id" < v."id" AND w."listed_venue_name" ~ '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1'
               AND regexp_replace(w."listed_venue_name", '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1', '\1') = regexp_replace(v."listed_venue_name", '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1', '\1'))));

UPDATE "concert_candidates" AS c
SET "listed_venue_name" = regexp_replace(c."listed_venue_name", '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1', '\1')
WHERE c."listed_venue_name" ~ '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1'
  AND NOT (c."resolved_place_id" IS NULL AND EXISTS (
    SELECT 1 FROM "concert_candidates" AS d
    WHERE d."resolved_place_id" IS NULL
      AND d."artist_id" = c."artist_id"
      AND d."local_date" = c."local_date"
      AND (d."listed_venue_name" = regexp_replace(c."listed_venue_name", '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1', '\1')
           OR (d."id" < c."id" AND d."listed_venue_name" ~ '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1'
               AND regexp_replace(d."listed_venue_name", '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1', '\1') = regexp_replace(c."listed_venue_name", '^(北海道|青森|岩手|宮城|秋田|山形|福島|茨城|栃木|群馬|埼玉|千葉|東京|神奈川|新潟|富山|石川|福井|山梨|長野|岐阜|静岡|愛知|三重|滋賀|京都|大阪|兵庫|奈良|和歌山|鳥取|島根|岡山|広島|山口|徳島|香川|愛媛|高知|福岡|佐賀|長崎|熊本|大分|宮崎|鹿児島|沖縄)[都道府県]? (?:\1[都道府県]? )*\1', '\1')))));

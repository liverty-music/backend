SET LOCAL lock_timeout = '5s';
-- Set comment to column: "last_find_time" on table: "concert_searches"
COMMENT ON COLUMN "concert_searches"."last_find_time" IS 'When a batch of found concerts last completed: each of them was then stored or staged for review; NULL if never';

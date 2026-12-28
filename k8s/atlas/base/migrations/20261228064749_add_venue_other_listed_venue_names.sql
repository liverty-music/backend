-- Modify "venues" table
ALTER TABLE "venues" ADD COLUMN "other_listed_venue_names" text[] NOT NULL DEFAULT '{}';
-- Set comment to column: "other_listed_venue_names" on table: "venues"
COMMENT ON COLUMN "venues"."other_listed_venue_names" IS 'Other listed venue names the venue is also found by: names of Venues merged into it. Only migrations write it.';

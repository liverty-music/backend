-- Set comment to column: "latitude" on table: "venues"
COMMENT ON COLUMN "venues"."latitude" IS 'WGS 84 latitude read from the map catalog at coordinates_fetch_time; cleared after 28 days';
-- Set comment to column: "longitude" on table: "venues"
COMMENT ON COLUMN "venues"."longitude" IS 'WGS 84 longitude read from the map catalog at coordinates_fetch_time; cleared after 28 days';

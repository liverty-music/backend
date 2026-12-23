-- Modify "artist_official_site" table
ALTER TABLE "artist_official_site" ADD CONSTRAINT "chk_artist_official_site_url_decided_by" CHECK (url_decided_by = ANY (ARRAY['catalog'::text, 'admin'::text])), ADD COLUMN "url_decided_by" text NOT NULL DEFAULT 'catalog';
-- Set comment to column: "url_decided_by" on table: "artist_official_site"
COMMENT ON COLUMN "artist_official_site"."url_decided_by" IS 'Who decided url: catalog (read from the music catalog) or admin. The daily refresh never replaces an admin''s URL. Rows from before the column existed are catalog.';

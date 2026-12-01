-- Modify "artists" table
ALTER TABLE "artists" ADD CONSTRAINT "chk_artists_hero_fanart_image_id_format" CHECK (hero_fanart_image_id ~ '^[A-Za-z0-9_-]{1,64}$'::text), ADD COLUMN "hero_fanart_image_id" text NULL;
-- Set comment to column: "hero_fanart_image_id" on table: "artists"
COMMENT ON COLUMN "artists"."hero_fanart_image_id" IS 'The fanart.tv id of the artist_background image the artist''s hero (the app''s own copies in the served bucket, under cdn/artists/{id}/{hero_fanart_image_id}/) was made from. NULL when the artist has no hero. Written only by the artist-hero-mirror job, after the copies are stored; it is part of an object key, hence the CHECK. The artist''s fanart may no longer list this id.';

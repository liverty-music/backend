-- Create "artist_similar_mbids" table
CREATE TABLE "artist_similar_mbids" (
  "mbid" uuid NOT NULL,
  "similar_mbids" uuid[] NOT NULL,
  PRIMARY KEY ("mbid")
);
-- Set comment to table: "artist_similar_mbids"
COMMENT ON TABLE "artist_similar_mbids" IS 'The artists similar to each artist with enough listeners in the applied listening dump (listening_dump_state). Rewritten whole by the listenbrainz-import job with each new dump.';
-- Set comment to column: "mbid" on table: "artist_similar_mbids"
COMMENT ON COLUMN "artist_similar_mbids"."mbid" IS 'The artist''s MBID, as the listening dump gives it';
-- Set comment to column: "similar_mbids" on table: "artist_similar_mbids"
COMMENT ON COLUMN "artist_similar_mbids"."similar_mbids" IS 'The MBIDs of its similar artists, most similar first';
-- Create "listening_dump_state" table
CREATE TABLE "listening_dump_state" (
  "singleton" boolean NOT NULL DEFAULT true,
  "dump_id" text NOT NULL,
  "listener_count" integer NOT NULL,
  PRIMARY KEY ("singleton"),
  CONSTRAINT "chk_listening_dump_state_singleton" CHECK (singleton)
);
-- Set comment to table: "listening_dump_state"
COMMENT ON TABLE "listening_dump_state" IS 'The listening dump the similar artists (artist_similar_mbids) were made from. At most one row; none until the first import.';
-- Set comment to column: "singleton" on table: "listening_dump_state"
COMMENT ON COLUMN "listening_dump_state"."singleton" IS 'Always true; the primary key keeps the table to one row';
-- Set comment to column: "dump_id" on table: "listening_dump_state"
COMMENT ON COLUMN "listening_dump_state"."dump_id" IS 'The identifier of the applied listening dump, such as 20261215-000003';
-- Set comment to column: "listener_count" on table: "listening_dump_state"
COMMENT ON COLUMN "listening_dump_state"."listener_count" IS 'The number of listeners the dump had; a dump with far fewer is refused';

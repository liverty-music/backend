-- atlas:txmode none

-- Only Artist.ListByKnownNames used this index, and release 2 of OpenSpec
-- change keep-similar-artists-in-own-db removes it: similar artists are no
-- longer matched by name. The release still running until then matches them
-- without the index, over the few thousand registered artists. Concurrently,
-- so no reader or writer of artists waits.

-- Drop index "idx_artists_known_names" from table: "artists"
DROP INDEX CONCURRENTLY IF EXISTS "idx_artists_known_names";
-- Set comment to column: "known_names" on table: "artists"
COMMENT ON COLUMN "artists"."known_names" IS 'Names the artist is found by: its name and every alias MusicBrainz gives for it, each once and normalized (Unicode NFKC, lowercased, surrounding white space removed, inner runs made one space). Name search matches parts of the registered artists'' known names.';

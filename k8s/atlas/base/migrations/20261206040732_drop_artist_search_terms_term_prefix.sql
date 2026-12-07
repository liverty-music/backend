-- atlas:txmode none

-- Drop index "idx_artist_search_terms_term_prefix" from table: "artist_search_terms"
-- No query reads it: the search matches a term by a part of it (the trigram
-- index) and the exact and prefix matches read musicbrainz.artists and
-- musicbrainz.artist_aliases. CONCURRENTLY, so the drop does not queue for an
-- exclusive lock behind a musicbrainz-import transaction and hold up every
-- search that arrives meanwhile.
DROP INDEX CONCURRENTLY IF EXISTS "idx_artist_search_terms_term_prefix";

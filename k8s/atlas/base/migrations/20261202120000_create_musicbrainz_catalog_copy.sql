-- OpenSpec change mirror-musicbrainz-catalog (design D1): Liverty Music's copy
-- of the MusicBrainz core dump, so no catalog read goes to musicbrainz.org.
--
-- Schema `musicbrainz` holds the copy as the dump has it (the `dbos` schema's
-- way: the source's name, written by hand because Atlas diffs schema app
-- only). `app.artist_markets` and `app.artist_search_terms` hold what we derive
-- from it and are also in schema.sql. The musicbrainz-import job is the only
-- writer; every table is rewritten by one transaction per dump.
--
-- pg_trgm serves the partial name match of `app.artist_search_terms`. It is
-- installed in schema app, the first one of the search_path, so `%`,
-- `similarity` and `gin_trgm_ops` resolve without qualification.

CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE SCHEMA IF NOT EXISTS musicbrainz;
COMMENT ON SCHEMA musicbrainz IS 'A copy of the MusicBrainz core dump (CC0 data only), written by the musicbrainz-import job. Never edited by hand.';

CREATE TABLE musicbrainz.artists (
    mbid TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    search_name TEXT NOT NULL,
    disambiguation TEXT,
    country TEXT,
    begin_date TEXT,
    end_date TEXT,
    activity_ended BOOLEAN NOT NULL,
    has_knowledge_base_entry BOOLEAN NOT NULL,
    fingerprint BYTEA NOT NULL,
    CONSTRAINT chk_artists_mbid_format CHECK (char_length(mbid) = 36),
    CONSTRAINT chk_artists_name_not_empty CHECK (name <> ''),
    CONSTRAINT chk_artists_country_format CHECK (country ~ '^[A-Z]{2}$'),
    CONSTRAINT chk_artists_begin_date_format CHECK (begin_date ~ '^[0-9]{4}(-[0-9]{2}(-[0-9]{2})?)?$'),
    CONSTRAINT chk_artists_end_date_format CHECK (end_date ~ '^[0-9]{4}(-[0-9]{2}(-[0-9]{2})?)?$')
);
CREATE INDEX idx_artists_search_name_prefix ON musicbrainz.artists (search_name text_pattern_ops);

COMMENT ON TABLE musicbrainz.artists IS 'Every artist of the MusicBrainz dump except its special-purpose artists. A row is replaced only when its fingerprint changes.';
COMMENT ON COLUMN musicbrainz.artists.mbid IS 'The artist''s MusicBrainz identifier';
COMMENT ON COLUMN musicbrainz.artists.name IS 'The artist''s name as MusicBrainz writes it';
COMMENT ON COLUMN musicbrainz.artists.search_name IS 'name in the form entity.SearchName returns (normalized, katakana folded to hiragana), by which a search matches it exactly or by prefix';
COMMENT ON COLUMN musicbrainz.artists.disambiguation IS 'MusicBrainz''s short note that tells the artist apart from others of the same name; NULL when it has none';
COMMENT ON COLUMN musicbrainz.artists.country IS 'ISO 3166-1 alpha-2 code of the country that contains the area MusicBrainz records for the artist, else the area where its activity began; NULL when neither lies in a country';
COMMENT ON COLUMN musicbrainz.artists.begin_date IS 'When the activity began as a partial ISO date (YYYY, YYYY-MM or YYYY-MM-DD); NULL when not recorded';
COMMENT ON COLUMN musicbrainz.artists.end_date IS 'When the activity ended as a partial ISO date; NULL while no end is recorded';
COMMENT ON COLUMN musicbrainz.artists.activity_ended IS 'True when MusicBrainz marks the activity as ended, also without an end date';
COMMENT ON COLUMN musicbrainz.artists.has_knowledge_base_entry IS 'True when MusicBrainz links the artist to a Wikidata entry, the signal that the artist is well known';
COMMENT ON COLUMN musicbrainz.artists.fingerprint IS 'SHA-256 over the artist''s row, its sorted aliases, homepage links and markets; the import compares it with the dump''s to write only the artists that changed';

CREATE TABLE musicbrainz.artist_aliases (
    mbid TEXT NOT NULL,
    position INTEGER NOT NULL,
    name TEXT NOT NULL,
    search_name TEXT NOT NULL,
    locale TEXT,
    type TEXT,
    is_primary BOOLEAN NOT NULL,
    PRIMARY KEY (mbid, position),
    CONSTRAINT chk_artist_aliases_type CHECK (type IN ('artist_name', 'legal_name', 'search_hint'))
);
CREATE INDEX idx_artist_aliases_search_name_prefix ON musicbrainz.artist_aliases (search_name text_pattern_ops);

COMMENT ON TABLE musicbrainz.artist_aliases IS 'The aliases MusicBrainz records for the artists of musicbrainz.artists';
COMMENT ON COLUMN musicbrainz.artist_aliases.mbid IS 'The artist''s MBID (musicbrainz.artists.mbid)';
COMMENT ON COLUMN musicbrainz.artist_aliases.position IS 'Place of the alias among the artist''s aliases, which the import sorts by name, locale and type so the same dump always gives the same positions';
COMMENT ON COLUMN musicbrainz.artist_aliases.name IS 'The alias as MusicBrainz writes it';
COMMENT ON COLUMN musicbrainz.artist_aliases.search_name IS 'name in the form entity.SearchName returns';
COMMENT ON COLUMN musicbrainz.artist_aliases.locale IS 'MusicBrainz''s locale of the alias ("ja", "en_US"); NULL when it gives none';
COMMENT ON COLUMN musicbrainz.artist_aliases.type IS 'artist_name, legal_name or search_hint; NULL when MusicBrainz gives no type. Kept although nothing reads it yet: adding it later would change every fingerprint and rewrite all rows (change mirror-musicbrainz-catalog, design D4b)';
COMMENT ON COLUMN musicbrainz.artist_aliases.is_primary IS 'True when the alias is the primary one for its locale';

CREATE TABLE musicbrainz.artist_homepage_links (
    mbid TEXT NOT NULL,
    position INTEGER NOT NULL,
    url TEXT NOT NULL,
    credit TEXT NOT NULL,
    ended BOOLEAN NOT NULL,
    PRIMARY KEY (mbid, position)
);

COMMENT ON TABLE musicbrainz.artist_homepage_links IS 'The official-homepage links MusicBrainz records for the artists of musicbrainz.artists';
COMMENT ON COLUMN musicbrainz.artist_homepage_links.mbid IS 'The artist''s MBID (musicbrainz.artists.mbid)';
COMMENT ON COLUMN musicbrainz.artist_homepage_links.position IS 'Place of the link in MusicBrainz''s order';
COMMENT ON COLUMN musicbrainz.artist_homepage_links.url IS 'The linked address';
COMMENT ON COLUMN musicbrainz.artist_homepage_links.credit IS 'The name the link is credited to; empty when MusicBrainz credits none';
COMMENT ON COLUMN musicbrainz.artist_homepage_links.ended IS 'True when MusicBrainz marks the link as no longer in use';

CREATE TABLE musicbrainz.artist_redirects (
    merged_mbid TEXT PRIMARY KEY,
    mbid TEXT NOT NULL,
    CONSTRAINT chk_artist_redirects_merged_mbid_format CHECK (char_length(merged_mbid) = 36),
    CONSTRAINT chk_artist_redirects_mbid_format CHECK (char_length(mbid) = 36)
);

COMMENT ON TABLE musicbrainz.artist_redirects IS 'MBIDs MusicBrainz merged into another artist; a lookup of the merged MBID resolves to the artist it was merged into';
COMMENT ON COLUMN musicbrainz.artist_redirects.merged_mbid IS 'The MBID that no longer names an artist';
COMMENT ON COLUMN musicbrainz.artist_redirects.mbid IS 'The MBID of the artist it was merged into';

CREATE TABLE musicbrainz.dump_state (
    singleton BOOLEAN PRIMARY KEY DEFAULT true,
    dump_id TEXT NOT NULL,
    markets TEXT[] NOT NULL,
    artist_count BIGINT NOT NULL,
    CONSTRAINT chk_dump_state_singleton CHECK (singleton)
);

COMMENT ON TABLE musicbrainz.dump_state IS 'The dump the copy was last brought in line with. At most one row; none until the first import.';
COMMENT ON COLUMN musicbrainz.dump_state.singleton IS 'Always true; the primary key keeps the table to one row';
COMMENT ON COLUMN musicbrainz.dump_state.dump_id IS 'The identifier of the applied dump, its directory name such as 20261202-002233';
COMMENT ON COLUMN musicbrainz.dump_state.markets IS 'The markets the dump was applied with, each a country and its language as configured ("JP:ja"), in configuration order';
COMMENT ON COLUMN musicbrainz.dump_state.artist_count IS 'The number of artists in musicbrainz.artists after the dump was applied';

-- The tables derived from the copy: see schema.sql.
CREATE TABLE app.artist_markets (
    mbid TEXT NOT NULL,
    market TEXT NOT NULL,
    PRIMARY KEY (mbid, market),
    CONSTRAINT chk_artist_markets_mbid_format CHECK (char_length(mbid) = 36),
    CONSTRAINT chk_artist_markets_market_format CHECK (market ~ '^[A-Z]{2}$')
);

COMMENT ON TABLE app.artist_markets IS 'The configured markets each catalog artist (musicbrainz.artists) is relevant to: its activity has not ended and it is from the market''s country, or it is well known and released in the country or has a name in the market''s language. Rewritten by the musicbrainz-import job together with the copy of the catalog. An artist relevant to no market has no row.';
COMMENT ON COLUMN app.artist_markets.mbid IS 'The catalog artist''s MBID (musicbrainz.artists.mbid)';
COMMENT ON COLUMN app.artist_markets.market IS 'The market''s country as an ISO 3166-1 alpha-2 code in upper case; the market''s language is recorded with the applied dump (musicbrainz.dump_state)';

CREATE TABLE app.artist_search_terms (
    mbid TEXT NOT NULL,
    term TEXT NOT NULL,
    PRIMARY KEY (mbid, term),
    CONSTRAINT chk_artist_search_terms_mbid_format CHECK (char_length(mbid) = 36),
    CONSTRAINT chk_artist_search_terms_term_not_empty CHECK (term <> '')
);
CREATE INDEX idx_artist_search_terms_term_trgm ON app.artist_search_terms USING gin (term gin_trgm_ops);
CREATE INDEX idx_artist_search_terms_term_prefix ON app.artist_search_terms (term text_pattern_ops);

COMMENT ON TABLE app.artist_search_terms IS 'Every name and alias of a catalog artist that is relevant to a market, in the search form entity.SearchName returns (normalized, katakana folded to hiragana), so a search can match a part of it. Rewritten by the musicbrainz-import job with artist_markets.';
COMMENT ON COLUMN app.artist_search_terms.mbid IS 'The catalog artist''s MBID (musicbrainz.artists.mbid)';
COMMENT ON COLUMN app.artist_search_terms.term IS 'One name or alias of the artist in the form entity.SearchName returns';

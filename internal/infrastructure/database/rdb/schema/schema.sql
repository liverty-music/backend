-- liverty-music backend database schema
-- This schema follows Clean Architecture principles by separating
-- user management, artist discovery, and concert notifications.

CREATE SCHEMA IF NOT EXISTS app;
SET search_path TO app, public;

-- Users table
CREATE TABLE IF NOT EXISTS users (
    id UUID PRIMARY KEY,
    provider_user_id TEXT UNIQUE NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    email TEXT NOT NULL,
    preferred_language TEXT NOT NULL,
    time_zone TEXT,
    full_name TEXT,
    phone_number TEXT,
    last_login_time TIMESTAMPTZ,
    email_verified BOOLEAN NOT NULL DEFAULT false,
    display_name TEXT,
    CONSTRAINT chk_users_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_users_full_name_len CHECK (full_name IS NULL OR char_length(full_name) BETWEEN 1 AND 200),
    CONSTRAINT chk_users_phone_number_e164 CHECK (phone_number IS NULL OR phone_number ~ '^\+[1-9][0-9]{1,14}$'),
    CONSTRAINT chk_users_email_len CHECK (char_length(email) <= 165),
    CONSTRAINT chk_users_display_name_len CHECK (display_name IS NULL OR char_length(display_name) BETWEEN 1 AND 20)
);

COMMENT ON TABLE users IS 'User profiles and authentication data';
COMMENT ON COLUMN users.last_login_time IS 'When the user last signed in, as reported by the identity provider''s sign-in notice. NULL until the first sign-in is recorded; only moves forward.';
COMMENT ON COLUMN users.id IS 'Unique user identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN users.provider_user_id IS 'The identity provider''s ID for the user (Zitadel sub claim), used for account sync';
COMMENT ON COLUMN users.email IS 'Primary contact and login identifier (at most 165 characters)';
COMMENT ON COLUMN users.name IS 'No longer read or written; dropped by a later migration';
COMMENT ON COLUMN users.display_name IS 'The public name the user chose, shown on the images they share (1-20 characters); NULL while the user has none';
COMMENT ON COLUMN users.preferred_language IS 'User preferred language code (e.g., en, ja). Set when the user is created.';
COMMENT ON COLUMN users.time_zone IS 'User time zone (IANA time zone database)';
COMMENT ON COLUMN users.full_name IS '本人確認 full name (1-200 characters) shown on the face of the user''s tickets; NULL until the user first gives it';
COMMENT ON COLUMN users.phone_number IS '本人確認 phone number in E.164 form shown on the face of the user''s tickets; NULL until the user first gives it';
COMMENT ON COLUMN users.email_verified IS 'Whether the user confirmed email with the code of an EmailVerification. The payment gates and passkey recovery read it.';

-- EmailVerifications: the confirmation of an email address a user has in
-- progress. The code is not stored: it follows from the id and a secret key.
CREATE TABLE IF NOT EXISTS email_verifications (
    id UUID PRIMARY KEY,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    email TEXT NOT NULL,
    attempts SMALLINT NOT NULL,
    create_time TIMESTAMPTZ NOT NULL,
    CONSTRAINT uq_email_verifications_user_id UNIQUE (user_id),
    CONSTRAINT chk_email_verifications_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_email_verifications_email_len CHECK (char_length(email) <= 165),
    CONSTRAINT chk_email_verifications_attempts CHECK (attempts BETWEEN 0 AND 5)
);

COMMENT ON TABLE email_verifications IS 'The one confirmation of an email address each user has in progress; a new one replaces it and confirming removes it.';
COMMENT ON COLUMN email_verifications.id IS 'UUIDv7; the code emailed to the address follows from it and a secret key.';
COMMENT ON COLUMN email_verifications.user_id IS 'The user who confirms the address';
COMMENT ON COLUMN email_verifications.email IS 'The address the code is sent to: the user''s own or one they want to change to (at most 165 characters)';
COMMENT ON COLUMN email_verifications.attempts IS 'How many codes were tried against it (0 to 5)';
COMMENT ON COLUMN email_verifications.create_time IS 'When the user asked for it; the code works for 1 hour from it';

-- Identities of removed users
CREATE TABLE IF NOT EXISTS deleted_user_identities (
    provider_user_id TEXT PRIMARY KEY
);

COMMENT ON TABLE deleted_user_identities IS 'Identity-provider IDs of removed users. A recorded ID gets no new user until it is forgotten, 90 seconds after the identity provider removed the identity, when no token of it is accepted any more.';
COMMENT ON COLUMN deleted_user_identities.provider_user_id IS 'The identity provider''s ID the removed user had';

-- Artists table
CREATE TABLE IF NOT EXISTS artists (
    id UUID PRIMARY KEY,
    name TEXT NOT NULL,
    mbid TEXT NOT NULL,
    listening_mbid TEXT,
    mbid_status TEXT NOT NULL DEFAULT 'unverified',
    mbid_candidates JSONB,
    fanart JSONB,
    fanart_sync_time TIMESTAMPTZ,
    hero_fanart_image_id TEXT,
    official_site_check_time TIMESTAMPTZ,
    activity_ended BOOLEAN NOT NULL DEFAULT false,
    known_names TEXT[] NOT NULL DEFAULT '{}',
    CONSTRAINT chk_artists_mbid_format CHECK (char_length(mbid) = 36),
    CONSTRAINT chk_artists_listening_mbid_format CHECK (char_length(listening_mbid) = 36),
    CONSTRAINT chk_artists_mbid_status CHECK (mbid_status IN ('unverified', 'verified', 'ambiguous')),
    CONSTRAINT chk_artists_hero_fanart_image_id_format CHECK (hero_fanart_image_id ~ '^[A-Za-z0-9_-]{1,64}$'),
    CONSTRAINT chk_artists_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7')
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_artists_mbid ON artists(mbid);
CREATE UNIQUE INDEX IF NOT EXISTS idx_artists_listening_mbid ON artists(listening_mbid);

COMMENT ON TABLE artists IS 'Musical artists or groups that users can subscribe to for concert notifications';
COMMENT ON COLUMN artists.id IS 'Unique artist identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN artists.name IS 'Artist or band name as displayed to users';
COMMENT ON COLUMN artists.mbid IS 'The artist''s own MusicBrainz Identifier (MBID format: xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx), by which its similar artists are looked up; differs from listening_mbid when the artist was first found under a namesake''s MBID and the MBID was corrected';
COMMENT ON COLUMN artists.listening_mbid IS 'The MBID the artist was first found under (until 2026-12 the former listening service''s, which could name a namesake): a later search or similar-artist result under it still resolves to the artist. Equal to mbid until the mbid is corrected; it never changes. NULL for an artist registered from a fan''s choice among an ambiguous artist''s namesakes. An MBID is the mbid or listening_mbid of at most one artist (checked by the application under an advisory lock); the unique index ignores NULLs.';
COMMENT ON COLUMN artists.mbid_status IS 'Whether mbid was checked against the music catalog''s artists of the same name: unverified (not yet), verified (checked, automatically or by an admin), ambiguous (several well-known namesakes: a fan who follows it chooses among them, and an admin can set the MBID). Verified artists whose activity has not ended are offered to fans; an ambiguous one with recorded namesakes only in name search.';
COMMENT ON COLUMN artists.mbid_candidates IS 'The well-known namesakes the MBID check recorded when it marked the artist ambiguous, as a JSON array in the order a fan and the admin console are shown them (the artist''s own MBID first when it is well known), each with its name, country, life span, disambiguation, official site, and the knowledge base''s Japanese name (local_name) and description, as read at that time. NULL unless mbid_status is ambiguous; written with the status and cleared when the MBID is verified.';
COMMENT ON COLUMN artists.fanart IS 'Cached fanart.tv API response containing community-curated artist images (thumb, background, logo, banner)';
COMMENT ON COLUMN artists.fanart_sync_time IS 'Timestamp of the last successful fanart.tv API sync for this artist';
COMMENT ON COLUMN artists.hero_fanart_image_id IS 'The fanart.tv id of the artist_background image the artist''s hero (the app''s own copies in the served bucket, under cdn/artists/{id}/{hero_fanart_image_id}/) was made from. NULL when the artist has no hero. Written only by the artist-hero-mirror job, after the copies are stored; it is part of an object key, hence the CHECK. The artist''s fanart may no longer list this id.';
COMMENT ON COLUMN artists.official_site_check_time IS 'Timestamp of the last official-site check in MusicBrainz for this artist, whatever the check found. NULL when never checked.';
COMMENT ON COLUMN artists.activity_ended IS 'True when MusicBrainz marks the artist''s activity as ended (a group dissolved, a solo artist died); false when it does not or before the artist was first read from MusicBrainz. Name search, charts and similar-artist lists leave out ended artists, and concert and ticket-sale searches skip them.';
COMMENT ON COLUMN artists.known_names IS 'Names the artist is found by: its name and every alias MusicBrainz gives for it, each once and normalized (Unicode NFKC, lowercased, surrounding white space removed, inner runs made one space). Name search matches parts of the registered artists'' known names.';

-- The markets each catalog artist is relevant to, derived from the copy of the
-- music catalog (schema musicbrainz, written by hand in a migration) by the
-- musicbrainz-import job. It carries no foreign key to the copy: Atlas diffs
-- schema app only.
CREATE TABLE IF NOT EXISTS artist_markets (
    mbid TEXT NOT NULL,
    market TEXT NOT NULL,
    PRIMARY KEY (mbid, market),
    CONSTRAINT chk_artist_markets_mbid_format CHECK (char_length(mbid) = 36),
    CONSTRAINT chk_artist_markets_market_format CHECK (market ~ '^[A-Z]{2}$')
);

COMMENT ON TABLE artist_markets IS 'The configured markets each catalog artist (musicbrainz.artists) is relevant to: its activity has not ended and it is from the market''s country, or it is well known and released in the country or has a name in the market''s language. Rewritten by the musicbrainz-import job together with the copy of the catalog. An artist relevant to no market has no row.';
COMMENT ON COLUMN artist_markets.mbid IS 'The catalog artist''s MBID (musicbrainz.artists.mbid)';
COMMENT ON COLUMN artist_markets.market IS 'The market''s country as an ISO 3166-1 alpha-2 code in upper case; the market''s language is recorded with the applied dump (musicbrainz.dump_state)';

-- The names of the catalog artists relevant to a market, which name search
-- matches in part (trigram index; the pg_trgm extension is created by a
-- migration, and scripts/atlas-dev.sh creates it in the dev database).
CREATE TABLE IF NOT EXISTS artist_search_terms (
    mbid TEXT NOT NULL,
    term TEXT NOT NULL,
    PRIMARY KEY (mbid, term),
    CONSTRAINT chk_artist_search_terms_mbid_format CHECK (char_length(mbid) = 36),
    CONSTRAINT chk_artist_search_terms_term_not_empty CHECK (term <> '')
);

CREATE INDEX IF NOT EXISTS idx_artist_search_terms_term_trgm ON artist_search_terms USING gin (term gin_trgm_ops);

COMMENT ON TABLE artist_search_terms IS 'Every name and alias of a catalog artist that is relevant to a market, in the search form entity.SearchName returns (normalized, katakana folded to hiragana), so a search can match a part of it. Rewritten by the musicbrainz-import job with artist_markets.';
COMMENT ON COLUMN artist_search_terms.mbid IS 'The catalog artist''s MBID (musicbrainz.artists.mbid)';
COMMENT ON COLUMN artist_search_terms.term IS 'One name or alias of the artist in the form entity.SearchName returns';

-- The similar artists of every artist (OpenSpec change
-- keep-similar-artists-in-own-db), worked out by the listenbrainz-import job
-- from one listening dump and replaced whole with each new one. Keyed by MBID,
-- not by artists.id: many similar artists are not registered when a list is
-- made. One array for each artist, not a row for each pair: a list is always
-- read and replaced whole.
CREATE TABLE IF NOT EXISTS artist_similar_mbids (
    mbid UUID PRIMARY KEY,
    similar_mbids UUID[] NOT NULL
);

COMMENT ON TABLE artist_similar_mbids IS 'The artists similar to each artist with enough listeners in the applied listening dump (listening_dump_state). Rewritten whole by the listenbrainz-import job with each new dump.';
COMMENT ON COLUMN artist_similar_mbids.mbid IS 'The artist''s MBID, as the listening dump gives it';
COMMENT ON COLUMN artist_similar_mbids.similar_mbids IS 'The MBIDs of its similar artists, most similar first';

CREATE TABLE IF NOT EXISTS listening_dump_state (
    singleton BOOLEAN PRIMARY KEY DEFAULT true,
    dump_id TEXT NOT NULL,
    listener_count INTEGER NOT NULL,
    CONSTRAINT chk_listening_dump_state_singleton CHECK (singleton)
);

COMMENT ON TABLE listening_dump_state IS 'The listening dump the similar artists (artist_similar_mbids) were made from. At most one row; none until the first import.';
COMMENT ON COLUMN listening_dump_state.singleton IS 'Always true; the primary key keeps the table to one row';
COMMENT ON COLUMN listening_dump_state.dump_id IS 'The identifier of the applied listening dump, such as 20261215-000003';
COMMENT ON COLUMN listening_dump_state.listener_count IS 'The number of listeners the dump had; a dump with far fewer is refused';

-- Artist official site
CREATE TABLE IF NOT EXISTS artist_official_site (
    id UUID PRIMARY KEY,
    artist_id UUID NOT NULL REFERENCES artists(id) ON DELETE CASCADE UNIQUE,
    url TEXT NOT NULL,
    url_decided_by TEXT NOT NULL DEFAULT 'catalog',
    CONSTRAINT chk_artist_official_site_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_artist_official_site_url_decided_by CHECK (url_decided_by IN ('catalog', 'admin'))
);

COMMENT ON TABLE artist_official_site IS 'Stores the official website URL for each artist, used for concert search grounding.';
COMMENT ON COLUMN artist_official_site.id IS 'Unique identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN artist_official_site.artist_id IS 'Reference to the artist (1:1 relationship)';
COMMENT ON COLUMN artist_official_site.url IS 'Official artist website URL';
COMMENT ON COLUMN artist_official_site.url_decided_by IS 'Who decided url: catalog (read from the music catalog) or admin. The daily refresh never replaces an admin''s URL. Rows from before the column existed are catalog.';

-- Venues table
CREATE TABLE IF NOT EXISTS venues (
    id UUID PRIMARY KEY,
    name TEXT NOT NULL,
    admin_area TEXT NOT NULL,
    google_place_id TEXT,
    latitude DOUBLE PRECISION,
    longitude DOUBLE PRECISION,
    listed_venue_name TEXT,
    admin_area_first_level BOOLEAN NOT NULL DEFAULT TRUE,
    time_zone TEXT NOT NULL,
    country_code TEXT NOT NULL GENERATED ALWAYS AS (left(admin_area, 2)) STORED,
    coordinates_fetch_time TIMESTAMPTZ,
    other_listed_venue_names TEXT[] NOT NULL DEFAULT '{}',
    CONSTRAINT chk_venues_name_not_empty CHECK (name <> ''),
    CONSTRAINT chk_venues_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_venues_admin_area_first_level CHECK (admin_area_first_level),
    CONSTRAINT chk_venues_coordinates_fetch_time CHECK ((latitude IS NULL) = (coordinates_fetch_time IS NULL))
);

COMMENT ON TABLE venues IS 'Physical locations where concerts and live events are hosted';
COMMENT ON COLUMN venues.id IS 'Unique venue identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN venues.name IS 'Venue name: the name its source listed, or the name a member saved; never a name read from the map catalog unsaved';
COMMENT ON COLUMN venues.admin_area IS 'Code of the first-level Area of the venue (e.g., JP-13, HK)';
COMMENT ON COLUMN venues.google_place_id IS 'Google Maps Place ID of the venue; kept indefinitely';
COMMENT ON COLUMN venues.latitude IS 'WGS 84 latitude read from the map catalog at coordinates_fetch_time; cleared after 28 days';
COMMENT ON COLUMN venues.longitude IS 'WGS 84 longitude read from the map catalog at coordinates_fetch_time; cleared after 28 days';
COMMENT ON COLUMN venues.admin_area_first_level IS 'Always true; with admin_area it lets the foreign key require a first-level Area';
COMMENT ON COLUMN venues.time_zone IS 'IANA time zone of the venue, in which its events'' wall-clock times are read; one of its country''s zones, equal to the Area''s zone when the Area has one';
COMMENT ON COLUMN venues.country_code IS 'Country of the venue, the first two letters of admin_area; with time_zone it lets the foreign key require a zone of that country';
COMMENT ON COLUMN venues.coordinates_fetch_time IS 'When the coordinates were read from the map catalog; set exactly when they are';
COMMENT ON COLUMN venues.listed_venue_name IS 'The name as first listed by a source or Organizer, normalized; the venue is found by it in its admin area, which avoids redundant Places API calls';
COMMENT ON COLUMN venues.other_listed_venue_names IS 'Other listed venue names the venue is also found by: names of Venues merged into it. Only migrations write it.';

-- Series type enum
CREATE TYPE series_type AS ENUM ('TOUR', 'SINGLE', 'FESTIVAL');

COMMENT ON TYPE series_type IS 'Classification of an event series: TOUR (multi-venue), SINGLE (single-venue standalone, possibly multi-day), FESTIVAL (multi-performer)';

-- Series visibility enum (first-party authoring). PASSWORD is reserved for a
-- future authoring extension; add it with ALTER TYPE when introduced.
CREATE TYPE series_visibility AS ENUM ('PUBLIC', 'UNLISTED');

COMMENT ON TYPE series_visibility IS 'Who can reach a first-party (organizer-authored) series: PUBLIC (normal discovery) or UNLISTED (signed tokenized URL only). NULL for discovered series.';

-- Event publish-state enum (first-party authoring lifecycle of one event).
-- SCHEDULED is reserved for a future authoring extension; add it with ALTER
-- TYPE when introduced.
CREATE TYPE event_publish_state AS ENUM ('DRAFT', 'PUBLISHED', 'CANCELLED');

COMMENT ON TYPE event_publish_state IS 'Publish lifecycle of an event of a first-party series: PUBLISHED (live), CANCELLED (terminal, keeps its slot). DRAFT is never stored.';

-- Organizers: the vetted business an admin creates to represent artists. Existence
-- is the vetting (no verified flag). status is the operational lifecycle
-- (1=provisioning, 2=active, 3=deactivated); provider_organizer_id links the
-- Organizer's Organization to this row and is set once provisioning creates it.
CREATE TABLE IF NOT EXISTS organizers (
    id UUID PRIMARY KEY,
    name TEXT NOT NULL,
    owner_email TEXT NOT NULL,
    provider_organizer_id TEXT,
    status SMALLINT NOT NULL,
    legal_name TEXT,
    representative_name TEXT,
    business_address TEXT,
    business_phone_number TEXT,
    contact_email TEXT,
    platform_fee_rate_bps INTEGER NOT NULL DEFAULT 800,
    short_name TEXT NOT NULL,
    CONSTRAINT chk_organizers_name_non_empty CHECK (name <> ''),
    CONSTRAINT chk_organizers_owner_email_non_empty CHECK (owner_email <> ''),
    CONSTRAINT chk_organizers_owner_email_len CHECK (char_length(owner_email) <= 165),
    CONSTRAINT chk_organizers_contact_email_len CHECK (contact_email IS NULL OR char_length(contact_email) <= 165),
    CONSTRAINT chk_organizers_short_name CHECK (short_name ~ '^[a-z][a-z0-9-]{2,31}$' AND short_name NOT IN ('admin', 'liverty-music')),
    CONSTRAINT chk_organizers_status CHECK (status BETWEEN 1 AND 3),
    CONSTRAINT chk_organizers_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_organizers_platform_fee_rate_bps CHECK (platform_fee_rate_bps BETWEEN 0 AND 3000),
    CONSTRAINT chk_organizers_business_details_together CHECK ((legal_name IS NULL AND representative_name IS NULL AND business_address IS NULL AND business_phone_number IS NULL AND contact_email IS NULL) OR (legal_name IS NOT NULL AND representative_name IS NOT NULL AND business_address IS NOT NULL AND business_phone_number IS NOT NULL AND contact_email IS NOT NULL)),
    CONSTRAINT chk_organizers_business_phone_e164 CHECK (business_phone_number IS NULL OR business_phone_number ~ '^\+[1-9][0-9]{1,14}$')
);
COMMENT ON TABLE organizers IS 'Vetted businesses (label / agency / promoter / self-publishing artist) that represent artists and sell their tickets';
COMMENT ON COLUMN organizers.id IS 'Unique organizer identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN organizers.name IS 'Organizer display name (label / agency / promoter / self-publishing artist)';
COMMENT ON COLUMN organizers.owner_email IS 'Email of the person who owns the Organizer (at most 165 characters); seeded as the owner identity of the Organizer''s Organization at the identity provider';
COMMENT ON COLUMN organizers.short_name IS 'The Organizer''s short name: 3-32 lowercase letters, digits and hyphens, starting with a letter, unique, never changed; admin and liverty-music are reserved. Names its Organization at the identity provider';
COMMENT ON COLUMN organizers.provider_organizer_id IS 'The identity provider''s ID for the Organizer (the Zitadel ID of the Organizer''s Organization); NULL until provisioning completes';
COMMENT ON COLUMN organizers.status IS 'Lifecycle state: 1=provisioning, 2=active, 3=deactivated';
COMMENT ON COLUMN organizers.legal_name IS '特商法 販売業者 legal name (1-200 characters); NULL until an admin enters the business details';
COMMENT ON COLUMN organizers.representative_name IS '特商法 representative or responsible person (1-100 characters); NULL until entered';
COMMENT ON COLUMN organizers.business_address IS '特商法 business address (1-300 characters); NULL until entered';
COMMENT ON COLUMN organizers.business_phone_number IS '特商法 business phone number in E.164 form; NULL until entered';
COMMENT ON COLUMN organizers.contact_email IS '特商法 contact email (at most 165 characters); NULL until entered';
COMMENT ON COLUMN organizers.platform_fee_rate_bps IS 'Platform fee applied to future orders, in basis points (0-3000). 800 for a new organizer; organizers that existed before per-organizer rates keep 500.';

CREATE UNIQUE INDEX IF NOT EXISTS uq_organizers_provider_organizer_id ON organizers(provider_organizer_id) WHERE provider_organizer_id IS NOT NULL;
COMMENT ON INDEX uq_organizers_provider_organizer_id IS 'One Organization maps to at most one Organizer; NULL while provisioning';
CREATE UNIQUE INDEX IF NOT EXISTS uq_organizers_short_name ON organizers(short_name);
COMMENT ON INDEX uq_organizers_short_name IS 'No two Organizers, in any status, share a short name';

-- Series table
CREATE TABLE IF NOT EXISTS series (
    id UUID PRIMARY KEY,
    title TEXT NOT NULL,
    type series_type NOT NULL,
    source_url TEXT,
    description TEXT,
    organizer_id UUID REFERENCES organizers(id),
    visibility series_visibility,
    unlisted_token TEXT,
    CONSTRAINT chk_series_title_not_empty CHECK (title <> ''),
    CONSTRAINT chk_series_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    -- A first-party series (organizer_id set) always carries visibility; a
    -- discovered series (organizer_id NULL) does not. Its publish state is
    -- derived from its events.publish_state, never stored here.
    CONSTRAINT chk_series_first_party_state CHECK (
        (organizer_id IS NULL AND visibility IS NULL) OR
        (organizer_id IS NOT NULL AND visibility IS NOT NULL)
    )
);

COMMENT ON TABLE series IS 'Parent aggregation above events. Owns metadata shared across every event in a tour, festival, or multi-day single-venue run. Cover image URL is derived from the series_cover_images join at read time.';
COMMENT ON COLUMN series.id IS 'Unique series identifier (UUIDv7, application-generated). Series has no content-derived key: cross-run identity is established by adopting the series_id already carried by its member events (matched on the events physical natural key); a fresh UUIDv7 series is minted only when no member event yet exists.';
COMMENT ON COLUMN series.title IS 'Series title shared across all member events (e.g. tour name, festival name)';
COMMENT ON COLUMN series.type IS 'Classification of the series; drives presentation and notification grouping';
COMMENT ON COLUMN series.source_url IS 'Optional series-level official URL (tour page, festival page); per-event URLs are not stored';
COMMENT ON COLUMN series.description IS 'Free-form body text of a first-party series page, authored by an organizer. NULL for discovered series or organizer series without a write-up.';
COMMENT ON COLUMN series.organizer_id IS 'Owning organizer for a first-party series; NULL marks a discovery-pipeline series. Non-null makes the series organizer-authored.';
COMMENT ON COLUMN series.visibility IS 'First-party visibility (PUBLIC / UNLISTED). NULL for discovered series.';
COMMENT ON COLUMN series.unlisted_token IS 'Backend-only HMAC-derived share token for an UNLISTED series; rotated by RegenerateToken. NULL unless the series is UNLISTED. Never exposed on read DTOs.';

-- Events table
CREATE TABLE IF NOT EXISTS events (
    id UUID PRIMARY KEY,
    series_id UUID REFERENCES series(id) ON DELETE CASCADE,
    venue_id UUID NOT NULL REFERENCES venues(id) ON DELETE CASCADE,
    listed_venue_name TEXT,
    other_listed_venue_names TEXT[] NOT NULL DEFAULT '{}',
    local_event_date DATE NOT NULL,
    local_start_time TIME,
    local_open_time TIME,
    publish_state event_publish_state,
    per_account_limit INTEGER,
    draft_series_id UUID REFERENCES series(id),
    draft_local_start_time TIME,
    draft_local_open_time TIME,
    draft_listed_venue_name TEXT,
    draft_per_account_limit INTEGER,
    CONSTRAINT chk_events_has_series CHECK (series_id IS NOT NULL OR draft_series_id IS NOT NULL),
    CONSTRAINT chk_events_outside_catalog CHECK (series_id IS NOT NULL OR (publish_state IS NULL AND listed_venue_name IS NULL AND local_start_time IS NULL AND local_open_time IS NULL)),
    CONSTRAINT chk_events_draft_excludes_publish_state CHECK (draft_series_id IS NULL OR publish_state IS NULL),
    CONSTRAINT chk_events_draft_columns CHECK (
        (draft_series_id IS NOT NULL AND draft_listed_venue_name IS NOT NULL AND draft_per_account_limit IS NOT NULL) OR
        (draft_series_id IS NULL AND draft_listed_venue_name IS NULL AND draft_per_account_limit IS NULL AND draft_local_start_time IS NULL AND draft_local_open_time IS NULL)
    ),
    CONSTRAINT chk_events_draft_local_times_whole_minutes CHECK (extract(second FROM draft_local_start_time) = 0 AND extract(second FROM draft_local_open_time) = 0),
    CONSTRAINT chk_events_draft_listed_venue_name CHECK (char_length(draft_listed_venue_name) BETWEEN 1 AND 255),
    CONSTRAINT chk_events_draft_per_account_limit CHECK (draft_per_account_limit BETWEEN 1 AND 10),
    CONSTRAINT chk_events_local_times_whole_minutes CHECK (extract(second FROM local_start_time) = 0 AND extract(second FROM local_open_time) = 0),
    CONSTRAINT chk_events_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_events_per_account_limit CHECK (per_account_limit BETWEEN 1 AND 10),
    CONSTRAINT chk_events_per_account_limit_first_party CHECK ((publish_state IS NULL) = (per_account_limit IS NULL)),
    CONSTRAINT chk_events_publish_state CHECK (publish_state <> 'DRAFT')
);

COMMENT ON TABLE events IS 'A single performance on a specific date at a specific venue, one row per concert. It is in the catalog (series_id set), is being prepared by an Organizer (draft_series_id set, its EventDraft), or both.';
COMMENT ON COLUMN events.id IS 'Unique event identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN events.series_id IS 'The series the event belongs to in the catalog, which fans see; NULL for an event only its Organizer knows. Series is a grouping parent, not a component of event identity.';
COMMENT ON COLUMN events.venue_id IS 'Reference to the venue hosting the event';
COMMENT ON COLUMN events.listed_venue_name IS 'Raw venue name as scraped from the source, preserved separately from the normalized venue record';
COMMENT ON COLUMN events.other_listed_venue_names IS 'Other venue names, normalized, that the event is also listed under: names an admin did not choose when resolving a duplicate, names replaced by another, and names of events merged into this one. A later discovery under one of them is a re-discovery of this event.';
COMMENT ON COLUMN events.local_event_date IS 'Date of the event';
COMMENT ON COLUMN events.local_start_time IS 'Wall-clock time the event starts at its venue, a time of day in whole minutes on local_event_date, read in the venue''s time_zone; NULL when not announced. The instant is computed by the application from the date, this time and the zone';
COMMENT ON COLUMN events.local_open_time IS 'Wall-clock time the doors open at the venue, read like local_start_time; NULL when not announced';
COMMENT ON COLUMN events.publish_state IS 'Publish lifecycle of an event of a first-party series (PUBLISHED / CANCELLED). NULL for an event of a discovered series and for one only its Organizer knows; DRAFT is not stored, it is what the Organizer API answers for an event with an EventDraft.';
COMMENT ON COLUMN events.draft_series_id IS 'The first-party series the EventDraft will be published in; set exactly when the event has an EventDraft, which fans never see';
COMMENT ON COLUMN events.draft_local_start_time IS 'Start time of the EventDraft, read like local_start_time; NULL when unknown';
COMMENT ON COLUMN events.draft_local_open_time IS 'Doors-open time of the EventDraft, read like local_start_time; NULL when unknown';
COMMENT ON COLUMN events.draft_listed_venue_name IS 'Venue name of the EventDraft as the Organizer member saw it, 1 to 255 characters';
COMMENT ON COLUMN events.draft_per_account_limit IS 'Per-account limit of the EventDraft, 1 to 10';
COMMENT ON COLUMN events.per_account_limit IS 'Most tickets one account may hold for the event across every ticket sale, seat type and official resale of it: 1 to 10 (one AdmissionCode presents at most 10 tickets), 4 when the Organizer gives none. Set exactly on an event of a first-party series; fixed once the event is PUBLISHED (checked by the application)';

CREATE INDEX IF NOT EXISTS idx_events_draft_series_id ON events (draft_series_id) WHERE draft_series_id IS NOT NULL;
COMMENT ON INDEX idx_events_draft_series_id IS 'Finds the events a first-party series is preparing';

-- Physical identity of a performance, one row per concert. An exclusion
-- constraint, because an unknown start time overlaps every start time of its
-- day; a unique index cannot say that. The btree_gist extension is created by a
-- migration and by scripts/atlas-dev.sh.
ALTER TABLE events ADD CONSTRAINT ex_events_identity EXCLUDE USING gist (
    venue_id WITH =,
    local_event_date WITH =,
    (CASE WHEN local_start_time IS NULL AND draft_local_start_time IS NULL
        THEN int4multirange(int4range(NULL, NULL))
        ELSE (CASE WHEN local_start_time IS NULL THEN int4multirange()
                ELSE int4multirange(int4range(EXTRACT(EPOCH FROM local_start_time)::int, EXTRACT(EPOCH FROM local_start_time)::int + 1)) END)
           + (CASE WHEN draft_local_start_time IS NULL THEN int4multirange()
                ELSE int4multirange(int4range(EXTRACT(EPOCH FROM draft_local_start_time)::int, EXTRACT(EPOCH FROM draft_local_start_time)::int + 1)) END)
    END) WITH &&
) DEFERRABLE INITIALLY IMMEDIATE;
COMMENT ON CONSTRAINT ex_events_identity ON events IS 'Physical identity of a performance: two events at one venue on one local date each have a start time and share none, counting for each the one fans see and the EventDraft''s. An event with neither leaves no room for a second one. CANCELLED events count, so a cancelled concert is not stored again. Deferrable so that two dates of one day can trade their start times in one transaction.';

-- Concerts table
CREATE TABLE IF NOT EXISTS concerts (
    event_id UUID PRIMARY KEY REFERENCES events(id) ON DELETE CASCADE
);

COMMENT ON TABLE concerts IS 'Music-specific event extension, linked 1:1 with events. Its performing artists are in concert_artists.';
COMMENT ON COLUMN concerts.event_id IS 'Reference to the generic event (PK/FK)';

-- Concert artists (M:N between concerts and artists). Keyed by the concert, not
-- the generic event, so artists attach only to the music kind of event.
CREATE TABLE IF NOT EXISTS concert_artists (
    event_id UUID NOT NULL REFERENCES concerts(event_id) ON DELETE CASCADE,
    artist_id UUID NOT NULL REFERENCES artists(id) ON DELETE CASCADE,
    PRIMARY KEY (event_id, artist_id)
);

COMMENT ON TABLE concert_artists IS 'M:N relation between concerts and performing artists. Supports festival lineups, co-headliners, and support acts.';
COMMENT ON COLUMN concert_artists.event_id IS 'Reference to the concert (its event id)';
COMMENT ON COLUMN concert_artists.artist_id IS 'Reference to the performing artist';

-- Performers of EventDrafts
CREATE TABLE IF NOT EXISTS event_draft_artists (
    event_id UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    artist_id UUID NOT NULL REFERENCES artists(id) ON DELETE CASCADE,
    PRIMARY KEY (event_id, artist_id)
);

COMMENT ON TABLE event_draft_artists IS 'The artists who will perform at an event as its EventDraft has them; rows exist only while the event has an EventDraft';
COMMENT ON COLUMN event_draft_artists.event_id IS 'The event being prepared';
COMMENT ON COLUMN event_draft_artists.artist_id IS 'The performing artist';

-- Series images: images an organizer uploaded for one of its Series. The row
-- id is a UUIDv7 that serves as both the creation-time source and the
-- cache-busting object-key token. The object key is
-- `{exposure}/{organizer_id}/{series_image_id}` where exposure is "internal" or
-- "cdn". No URL is stored; it is derived at read time.
CREATE TABLE IF NOT EXISTS series_images (
    id           UUID       PRIMARY KEY,
    organizer_id UUID       NOT NULL REFERENCES organizers(id),
    attributes   JSONB      NOT NULL DEFAULT '{}',
    CONSTRAINT chk_series_images_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7')
);

COMMENT ON TABLE series_images IS 'Images uploaded by an organizer for its Series. The row id is the UUIDv7 that forms the object-key basename ({org}/{id} in the internal bucket, cdn/{org}/{id}/ in the served bucket); content_type is stored in attributes.';
COMMENT ON COLUMN series_images.id IS 'Unique series image identifier (UUIDv7, application-generated). Doubles as the cache-busting version token in the object key; a new upload mints a new id.';
COMMENT ON COLUMN series_images.organizer_id IS 'Owning Organizer. Used as the stable per-Organizer segment of the object key.';
COMMENT ON COLUMN series_images.attributes IS 'Upload metadata as JSONB: {"content_type": "image/jpeg"}. May include width/height later.';

-- Series cover images: the one SeriesImage shown as each Series' cover
-- (uq_series_cover_images_series).
CREATE TABLE IF NOT EXISTS series_cover_images (
    series_id       UUID NOT NULL REFERENCES series(id)        ON DELETE CASCADE,
    series_image_id UUID NOT NULL REFERENCES series_images(id) ON DELETE CASCADE,
    PRIMARY KEY (series_id, series_image_id)
);

COMMENT ON TABLE series_cover_images IS 'The cover SeriesImage of a Series. One cover per series (uq_series_cover_images_series).';
COMMENT ON COLUMN series_cover_images.series_id IS 'The Series whose cover this is.';
COMMENT ON COLUMN series_cover_images.series_image_id IS 'The SeriesImage shown as the cover.';

CREATE UNIQUE INDEX IF NOT EXISTS uq_series_cover_images_series ON series_cover_images(series_id);
COMMENT ON INDEX uq_series_cover_images_series IS 'At most one cover image per series.';

-- User artist follows
CREATE TABLE IF NOT EXISTS followed_artists (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    artist_id UUID NOT NULL REFERENCES artists(id) ON DELETE CASCADE,
    hype TEXT NOT NULL DEFAULT 'nearby',
    hype_set_by TEXT NOT NULL DEFAULT 'default',
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, artist_id),
    CONSTRAINT chk_followed_artists_hype CHECK (hype IN ('watch', 'home', 'nearby', 'away')),
    CONSTRAINT chk_followed_artists_hype_set_by CHECK (hype_set_by IN ('default', 'fan', 'inference'))
);

COMMENT ON TABLE followed_artists IS 'Tracks which artists a user is following for discovery and personalization';
COMMENT ON COLUMN followed_artists.user_id IS 'Reference to the user who is following';
COMMENT ON COLUMN followed_artists.artist_id IS 'Reference to the artist being followed';
COMMENT ON COLUMN followed_artists.hype IS 'User enthusiasm tier: watch (no notifications), home (home area only), nearby (within ~200km of home, default), or away (all concerts)';
COMMENT ON COLUMN followed_artists.hype_set_by IS 'Who set the hype level: default (the level a new follow starts at), fan (chosen by the fan; never changed by the app), or inference (raised by the app to match a concert the fan''s journey showed interest in)';
COMMENT ON COLUMN followed_artists.create_time IS 'When the user followed the artist; orders follows of the same hype level when a lower follow limit removes some (follows that existed before the column have the time of its migration)';

-- New follows per day (the daily cap on new follows)
CREATE TABLE IF NOT EXISTS follow_creations (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now()
);

COMMENT ON TABLE follow_creations IS 'One row per follow a user stored, kept when the follow is removed, so following and unfollowing the same artists still counts toward the daily cap of 50 new follows; rows older than 2 days are deleted by the next follow';
COMMENT ON COLUMN follow_creations.user_id IS 'The user who followed an artist';
COMMENT ON COLUMN follow_creations.create_time IS 'When the follow was stored';

CREATE INDEX IF NOT EXISTS idx_follow_creations_user_id_create_time ON follow_creations(user_id, create_time);
COMMENT ON INDEX idx_follow_creations_user_id_create_time IS 'Counts a user''s new follows since the start of the day and prunes the old ones';

-- Follow plans (how many artists a fan may follow, and the paid subscription behind it)
CREATE TABLE IF NOT EXISTS follow_plans (
    user_id UUID NOT NULL PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    tier TEXT NOT NULL,
    status TEXT NOT NULL,
    next_tier TEXT,
    period_end_time TIMESTAMPTZ,
    provider_customer_id TEXT,
    provider_subscription_id TEXT,
    kept_artist_ids UUID[] NOT NULL DEFAULT '{}',
    CONSTRAINT chk_follow_plans_tier CHECK (tier IN ('live_house', 'hall', 'arena')),
    CONSTRAINT chk_follow_plans_status CHECK (status IN ('active', 'payment_failed')),
    CONSTRAINT chk_follow_plans_next_tier CHECK (next_tier IN ('live_house', 'hall')),
    CONSTRAINT chk_follow_plans_kept_artist_ids CHECK (cardinality(kept_artist_ids) <= 100),
    CONSTRAINT chk_follow_plans_provider_customer_id CHECK (char_length(provider_customer_id) BETWEEN 1 AND 255),
    CONSTRAINT chk_follow_plans_provider_subscription_id CHECK (char_length(provider_subscription_id) BETWEEN 1 AND 255),
    CONSTRAINT uq_follow_plans_provider_subscription_id UNIQUE (provider_subscription_id)
);

COMMENT ON TABLE follow_plans IS 'The follow plan a user holds, mirroring the payment provider''s subscription; a user with no row is on live_house';
COMMENT ON COLUMN follow_plans.user_id IS 'The user who holds the plan';
COMMENT ON COLUMN follow_plans.tier IS 'The plan in effect now: live_house (30 artists, free), hall (50, 300 JPY a month) or arena (100, 700 JPY a month)';
COMMENT ON COLUMN follow_plans.status IS 'active, or payment_failed while the payment provider retries a failed renewal';
COMMENT ON COLUMN follow_plans.next_tier IS 'The smaller tier the plan moves to when the current period ends; NULL when no change is scheduled';
COMMENT ON COLUMN follow_plans.period_end_time IS 'When the current paid period ends; NULL at live_house';
COMMENT ON COLUMN follow_plans.provider_customer_id IS 'The payment provider''s customer record of the user, kept after a plan ends so a later payment reuses it';
COMMENT ON COLUMN follow_plans.provider_subscription_id IS 'The payment provider''s subscription of the paid tier; NULL at live_house';
COMMENT ON COLUMN follow_plans.kept_artist_ids IS 'Artists the user chose to keep when the follow limit drops; cleared when the limit drops';

-- Concert searches table (the latest search per artist)
CREATE TABLE IF NOT EXISTS concert_searches (
    artist_id UUID NOT NULL REFERENCES artists(id) ON DELETE CASCADE,
    search_time TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    status TEXT NOT NULL DEFAULT 'completed',
    last_find_time TIMESTAMPTZ,
    PRIMARY KEY (artist_id)
);

COMMENT ON TABLE concert_searches IS 'Tracks when each artist was last searched for concerts via external APIs';
COMMENT ON COLUMN concert_searches.artist_id IS 'Reference to the artist that was searched';
COMMENT ON COLUMN concert_searches.search_time IS 'Timestamp of the most recent external search';
COMMENT ON COLUMN concert_searches.status IS 'Search job status: pending, completed, or failed';
COMMENT ON COLUMN concert_searches.last_find_time IS 'Timestamp of the most recent search that discovered at least one new concert; NULL if none ever found';

-- Ticket journeys table (per-fan ticket acquisition tracking)
CREATE TABLE IF NOT EXISTS ticket_journeys (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    event_id UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    status SMALLINT NOT NULL,
    status_set_by TEXT NOT NULL DEFAULT 'fan',
    PRIMARY KEY (user_id, event_id),
    CONSTRAINT chk_ticket_journeys_status CHECK (status BETWEEN 1 AND 5),
    CONSTRAINT chk_ticket_journeys_status_set_by CHECK (status_set_by IN ('fan', 'platform', 'inference'))
);

COMMENT ON TABLE ticket_journeys IS 'Per-user ticket acquisition status tracking for events. Status values: 1=TRACKING, 2=APPLIED, 3=LOST, 4=UNPAID, 5=PAID';
COMMENT ON COLUMN ticket_journeys.user_id IS 'Reference to the fan tracking this event';
COMMENT ON COLUMN ticket_journeys.event_id IS 'Reference to the event being tracked';
COMMENT ON COLUMN ticket_journeys.status IS 'Ticket journey status: 1=TRACKING, 2=APPLIED, 3=LOST, 4=UNPAID, 5=PAID';
COMMENT ON COLUMN ticket_journeys.status_set_by IS 'Who set the status: fan, platform (Applied for a lottery entry or Paid for a paid order on Liverty Music), or inference (Tracking after the fan added the concert to their calendar; replaces no journey)';

-- Push subscriptions table
CREATE TABLE IF NOT EXISTS push_subscriptions (
    id UUID PRIMARY KEY,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    endpoint TEXT NOT NULL UNIQUE,
    p256dh TEXT NOT NULL,
    auth TEXT NOT NULL,
    CONSTRAINT chk_push_subscriptions_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7')
);

COMMENT ON TABLE push_subscriptions IS 'Browser Web Push subscription data for delivering notifications';
COMMENT ON COLUMN push_subscriptions.id IS 'Unique identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN push_subscriptions.user_id IS 'Reference to the user who owns this subscription';
COMMENT ON COLUMN push_subscriptions.endpoint IS 'Push service endpoint URL provided by the browser';
COMMENT ON COLUMN push_subscriptions.p256dh IS 'ECDH public key for payload encryption (Base64url-encoded)';
COMMENT ON COLUMN push_subscriptions.auth IS 'Authentication secret for payload encryption (Base64url-encoded)';

-- Notifications log
-- One row per logical user-facing notification (new-concert alert, sales reminder,
-- sales-phase announcement, ...). It holds what the fan sees: what the notification is
-- about and whether the fan has read it. The message is rendered from the subject each
-- time, and the delivery outcome is only logged.
CREATE TABLE IF NOT EXISTS notifications (
    id UUID PRIMARY KEY,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    type TEXT NOT NULL,
    subject JSONB NOT NULL,
    create_time TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    read_time TIMESTAMPTZ,
    CONSTRAINT chk_notifications_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7')
);

COMMENT ON TABLE notifications IS 'Notification log: one durable record per user-facing notification, with what it is about and whether the fan has read it. Its message is rendered from the subject each time.';
COMMENT ON COLUMN notifications.id IS 'Unique notification identifier (UUIDv7, application-generated). Propagated into the push payload data.notification_id as the end-to-end correlation key.';
COMMENT ON COLUMN notifications.user_id IS 'Reference to the recipient user';
COMMENT ON COLUMN notifications.type IS 'Notification type: new_concerts, sales_reminder, ticket_sale_announcement, lottery_win, resale_win, lottery_loss, resale_entry_lapsed, resale_entry_lost, concert_cancelled, order_refunded';
COMMENT ON COLUMN notifications.subject IS 'The ids of the records the notification is about (artist_id, event_ids, event_id, ticket_sale_id, stage, order_id, lottery_entry_id, resale_entry_id), as its type defines';
COMMENT ON COLUMN notifications.create_time IS 'Timestamp when the notification record was created';
COMMENT ON COLUMN notifications.read_time IS 'Timestamp when the user marked the notification read; NULL until read';

-- Emails
-- One row per email the product decides to send. The row holds no address, subject or
-- body: the mail service keeps the sent message, and finds it by this id.
CREATE TABLE IF NOT EXISTS emails (
    id UUID PRIMARY KEY,
    kind TEXT NOT NULL,
    create_time TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_emails_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_emails_kind CHECK (kind <> '')
);

COMMENT ON TABLE emails IS 'Email log: one record per email the product decided to send, with its kind. The address, subject and body are not kept; the mail service holds the sent message and is asked for it by this id (metadata email_id).';
COMMENT ON COLUMN emails.id IS 'Unique email identifier (UUIDv7, application-generated). Sent to the mail service as the email_id metadata of the message, so a send that ran again can find the message it already sent.';
COMMENT ON COLUMN emails.kind IS 'Which email it is: order_confirmation, order_cancellation, order_refund, lottery_loss, resale_entry_ended, resale_sold, passkey_registration_link, passkey_change, sign_in_links, email_verification_code, email_address_taken, email_change_requested, email_change_done; user_verification on rows from before the product issued its own codes';
COMMENT ON COLUMN emails.create_time IS 'Timestamp when the send was decided and the record created';

-- Concert candidates (approval queue)
-- Concerts discovered by the Gemini search pipeline are held here in a pending
-- state until a developer approves them in the admin console. Venue resolution
-- (Google Places) runs at staging time and only its place id is kept on the row,
-- so the reviewer can judge venue accuracy; the canonical venues row is created
-- only on approval. This table holds only pending rows — both approve and reject delete
-- the row. Discovery leaves out a listing that rejected_concerts holds, so only a
-- corrected listing re-enters the queue.
CREATE TABLE IF NOT EXISTS concert_candidates (
    id UUID PRIMARY KEY,
    artist_id UUID NOT NULL REFERENCES artists(id) ON DELETE CASCADE,
    series_id UUID NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    title TEXT NOT NULL,
    local_date DATE NOT NULL,
    local_start_time TIME,
    local_open_time TIME,
    listed_venue_name TEXT NOT NULL,
    admin_area TEXT,
    source_url TEXT,
    resolved_place_id TEXT,
    time_zone TEXT,
    find_time TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_concert_candidates_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7')
);

COMMENT ON TABLE concert_candidates IS 'Approval queue for AI-discovered concerts. Holds only pending rows; approve publishes and deletes, reject logs and deletes. Discovery leaves out concerts already published, pending here, or held as the same listing in rejected_concerts.';
COMMENT ON COLUMN concert_candidates.id IS 'Unique concert candidate identifier (UUIDv7, application-generated). Exposed to the admin console as ConcertCandidateId.';
COMMENT ON COLUMN concert_candidates.artist_id IS 'The performing artist this concert was discovered for.';
COMMENT ON COLUMN concert_candidates.series_id IS 'Parent series this staged event belongs to. The series row is created at discovery time (when the group series_id is resolved), so this is a real foreign key by staging time; approval inserts the event under it without minting a new series. type/title/source_url live on the series row.';
COMMENT ON COLUMN concert_candidates.title IS 'Descriptive title extracted for the concert (e.g. tour or show name).';
COMMENT ON COLUMN concert_candidates.local_date IS 'Scheduled calendar date of the concert in the venue local timezone.';
COMMENT ON COLUMN concert_candidates.local_start_time IS 'Wall-clock start time at the venue, in whole minutes, as the source states it; read in time_zone. NULL when the source did not state one.';
COMMENT ON COLUMN concert_candidates.local_open_time IS 'Wall-clock doors-open time at the venue, read like local_start_time. NULL when not announced.';
COMMENT ON COLUMN concert_candidates.listed_venue_name IS 'Raw venue name exactly as scraped from the source, preserved for review.';
COMMENT ON COLUMN concert_candidates.admin_area IS 'Administrative area extracted by Gemini for the concert. NULL when not extracted.';
COMMENT ON COLUMN concert_candidates.source_url IS 'Source URL where the concert was found. NULL when not provided.';
COMMENT ON COLUMN concert_candidates.time_zone IS 'IANA time zone of the venue as discovery resolved it: the Area''s zone, else the source''s when it is one of the country''s zones; NULL when neither is known';
COMMENT ON COLUMN concert_candidates.resolved_place_id IS 'Google Places place id of the resolved venue. NULL when the listed name could not be resolved.';
COMMENT ON COLUMN concert_candidates.find_time IS 'Timestamp when the discovery pipeline staged this concert. Used to order the review queue.';

-- Rejected concerts (append-only)
-- Every rejection is recorded here for search-quality analysis, and discovery
-- reads it to leave out a found event that is the same listing as an entry
-- (artist, local date, listed venue, start time). artist_id has no foreign key
-- so history survives artist deletion.
CREATE TABLE IF NOT EXISTS rejected_concerts (
    id UUID PRIMARY KEY,
    artist_id UUID NOT NULL,
    artist_name TEXT NOT NULL,
    title TEXT NOT NULL,
    local_date DATE NOT NULL,
    local_start_time TIME,
    local_open_time TIME,
    listed_venue_name TEXT NOT NULL,
    admin_area TEXT,
    source_url TEXT,
    resolved_place_id TEXT,
    time_zone TEXT,
    reason TEXT NOT NULL,
    reviewed_by TEXT,
    reject_time TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_rejected_concerts_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7')
);

COMMENT ON TABLE rejected_concerts IS 'Append-only record of rejected concert candidates, used for searcher-quality analysis and by discovery, which leaves out a found event that is the same listing (artist, local date, listed venue, start time) as an entry.';
COMMENT ON COLUMN rejected_concerts.id IS 'Unique rejected concert identifier (UUIDv7, application-generated).';
COMMENT ON COLUMN rejected_concerts.artist_id IS 'The performing artist the rejected concert was discovered for. Intentionally not a foreign key so the log survives artist deletion.';
COMMENT ON COLUMN rejected_concerts.artist_name IS 'Artist display name captured at rejection time for readability.';
COMMENT ON COLUMN rejected_concerts.title IS 'Descriptive title of the rejected concert.';
COMMENT ON COLUMN rejected_concerts.local_date IS 'Scheduled calendar date of the rejected concert.';
COMMENT ON COLUMN rejected_concerts.local_start_time IS 'Wall-clock start time of the rejected concert at its venue, in whole minutes, read in time_zone. NULL when unknown.';
COMMENT ON COLUMN rejected_concerts.local_open_time IS 'Wall-clock doors-open time of the rejected concert, read like local_start_time. NULL when unknown.';
COMMENT ON COLUMN rejected_concerts.listed_venue_name IS 'Raw scraped venue name of the rejected concert.';
COMMENT ON COLUMN rejected_concerts.admin_area IS 'Administrative area extracted for the rejected concert. NULL when not extracted.';
COMMENT ON COLUMN rejected_concerts.source_url IS 'Source URL of the rejected concert. NULL when not provided.';
COMMENT ON COLUMN rejected_concerts.time_zone IS 'IANA time zone of the venue as discovery resolved it, kept from the candidate; NULL when it had none';
COMMENT ON COLUMN rejected_concerts.resolved_place_id IS 'Google Places place id of the resolved venue at rejection time. NULL when unresolved.';
COMMENT ON COLUMN rejected_concerts.reason IS 'Reviewer-provided reason for rejecting the concert.';
COMMENT ON COLUMN rejected_concerts.reviewed_by IS 'Identity (Zitadel subject) of the developer who rejected the concert. NULL when unavailable.';
COMMENT ON COLUMN rejected_concerts.reject_time IS 'Timestamp when the concert was rejected.';

-- ============================================================
-- Indexes
-- ============================================================

-- Users indexes
CREATE UNIQUE INDEX IF NOT EXISTS uq_users_email_lower ON users(lower(email));
COMMENT ON INDEX uq_users_email_lower IS 'One user per email address when letter case is ignored; also serves the lookup by email that ignores letter case (passkey recovery)';

-- Artists indexes
CREATE INDEX IF NOT EXISTS idx_artists_name ON artists(name);
COMMENT ON INDEX idx_artists_name IS 'Speeds up artist search by name';

-- Venues indexes
CREATE UNIQUE INDEX IF NOT EXISTS idx_venues_google_place_id ON venues (google_place_id) WHERE google_place_id IS NOT NULL;
COMMENT ON INDEX idx_venues_google_place_id IS 'Ensures uniqueness of Google Maps Place ID across venue records';

CREATE UNIQUE INDEX IF NOT EXISTS idx_venues_listed_name_admin_area
    ON venues (listed_venue_name, admin_area) NULLS NOT DISTINCT
    WHERE listed_venue_name IS NOT NULL;
COMMENT ON INDEX idx_venues_listed_name_admin_area IS 'One venue per exact listed venue name and admin area; VenueRepository.Create also looks for the same listed venue under a lock of the admin area';

-- Series indexes (first-party authoring)
CREATE INDEX IF NOT EXISTS idx_series_organizer_id ON series(organizer_id) WHERE organizer_id IS NOT NULL;
COMMENT ON INDEX idx_series_organizer_id IS 'Optimizes listing an organizer own authored series (List) and ownership checks';

CREATE UNIQUE INDEX IF NOT EXISTS uq_series_unlisted_token ON series(unlisted_token) WHERE unlisted_token IS NOT NULL;
COMMENT ON INDEX uq_series_unlisted_token IS 'Resolves an UNLISTED series from its share token on the public read path and enforces token uniqueness';

-- Events indexes
CREATE INDEX IF NOT EXISTS idx_events_local_event_date ON events(local_event_date);
COMMENT ON INDEX idx_events_local_event_date IS 'Speeds up date-based event searches and calendar views';

CREATE INDEX IF NOT EXISTS idx_events_venue_id ON events(venue_id);
COMMENT ON INDEX idx_events_venue_id IS 'Optimizes listing events by venue';

CREATE INDEX IF NOT EXISTS idx_events_series_id ON events(series_id);
COMMENT ON INDEX idx_events_series_id IS 'Optimizes listing all events belonging to a series';

-- Concert artists indexes
CREATE INDEX IF NOT EXISTS idx_concert_artists_artist_id ON concert_artists(artist_id);
COMMENT ON INDEX idx_concert_artists_artist_id IS 'Optimizes lookup of all events for a given artist (reverse direction of the composite PK)';

-- Followed artists indexes
CREATE INDEX IF NOT EXISTS idx_followed_artists_artist_id ON followed_artists(artist_id);
COMMENT ON INDEX idx_followed_artists_artist_id IS 'Optimizes finding all followers of an artist';

-- Ticket journeys indexes
CREATE INDEX IF NOT EXISTS idx_ticket_journeys_event_id ON ticket_journeys(event_id);

-- Push subscriptions indexes
CREATE INDEX IF NOT EXISTS idx_push_subscriptions_user_id ON push_subscriptions(user_id);

-- Notifications indexes
CREATE INDEX IF NOT EXISTS idx_notifications_user_created ON notifications(user_id, create_time DESC);
COMMENT ON INDEX idx_notifications_user_created IS 'Optimizes the notification center query: a user''s notifications newest first';

-- Concert candidates indexes
-- Two partial unique indexes form the NULL-safe natural key: when the venue
-- resolved, dedup on the canonical place id; otherwise fall back to the raw
-- listed venue name. They never overlap because the predicates are mutually
-- exclusive on resolved_place_id IS [NOT] NULL.
CREATE UNIQUE INDEX IF NOT EXISTS uq_concert_candidates_by_place ON concert_candidates(artist_id, local_date, resolved_place_id) WHERE resolved_place_id IS NOT NULL;
COMMENT ON INDEX uq_concert_candidates_by_place IS 'Natural-key dedup for resolved venues: one pending row per (artist, date, place id).';

CREATE UNIQUE INDEX IF NOT EXISTS uq_concert_candidates_by_listed_name ON concert_candidates(artist_id, local_date, listed_venue_name) WHERE resolved_place_id IS NULL;
COMMENT ON INDEX uq_concert_candidates_by_listed_name IS 'Natural-key dedup fallback when the venue did not resolve: one pending row per (artist, date, raw listed name).';

CREATE INDEX IF NOT EXISTS idx_concert_candidates_find_time ON concert_candidates(find_time);
COMMENT ON INDEX idx_concert_candidates_find_time IS 'Orders the review queue by discovery time';

CREATE INDEX IF NOT EXISTS idx_concert_candidates_series_id ON concert_candidates(series_id);
COMMENT ON INDEX idx_concert_candidates_series_id IS 'Optimizes reading and deleting a series'' candidates and the foreign key check of a series delete';

-- Rejected concerts indexes
CREATE INDEX IF NOT EXISTS idx_rejected_concerts_artist_id ON rejected_concerts(artist_id);
COMMENT ON INDEX idx_rejected_concerts_artist_id IS 'Supports per-artist analysis of repeated rejection patterns and discovery reading an artist''s entries';

CREATE INDEX IF NOT EXISTS idx_rejected_concerts_reject_time ON rejected_concerts(reject_time);
COMMENT ON INDEX idx_rejected_concerts_reject_time IS 'Supports time-windowed analysis of rejections';

-- Organizer-artist association: an organizer represents many artists, and each
-- artist is represented by at most one organizer (uq_organizer_artists_artist_id).
-- Deactivation and disassociation delete rows, freeing the artist for re-association.
CREATE TABLE IF NOT EXISTS organizer_artists (
    organizer_id UUID NOT NULL REFERENCES organizers(id) ON DELETE CASCADE,
    artist_id UUID NOT NULL REFERENCES artists(id) ON DELETE CASCADE,
    PRIMARY KEY (organizer_id, artist_id)
);
COMMENT ON TABLE organizer_artists IS 'Links an organizer to the artists it represents';
COMMENT ON COLUMN organizer_artists.organizer_id IS 'Organizer that represents the artist';
COMMENT ON COLUMN organizer_artists.artist_id IS 'Artist represented by the organizer';

CREATE UNIQUE INDEX IF NOT EXISTS uq_organizer_artists_artist_id ON organizer_artists(artist_id);
COMMENT ON INDEX uq_organizer_artists_artist_id IS 'Each artist is represented by at most one organizer';

-- Identity verifications table
-- The result of a fan's 本人確認 (identity check): binds one account (users
-- row) to a verified real person via JPKI or the driver's-licence fallback
-- (Pocket Sign Verify). The person key is the Pocket Sign User.id
-- (provider_user_id), scoped to Liverty Music's account at the provider. No 基本4情報, no raw certificate, no 個人番号
-- is ever stored here — only the result.
-- The partial unique index (uq_identity_verifications_active_provider_user_id)
-- enforces the invariant: at most one row with status='ACTIVE' per provider_user_id.
CREATE TABLE IF NOT EXISTS identity_verifications (
    id UUID PRIMARY KEY,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    method SMALLINT NOT NULL,
    provider_user_id TEXT NOT NULL,
    dedupe_strength SMALLINT NOT NULL,
    verify_time TIMESTAMPTZ NOT NULL,
    status SMALLINT NOT NULL,
    CONSTRAINT chk_identity_verifications_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_identity_verifications_method CHECK (method BETWEEN 1 AND 2),
    CONSTRAINT chk_identity_verifications_dedupe_strength CHECK (dedupe_strength BETWEEN 1 AND 2),
    CONSTRAINT chk_identity_verifications_status CHECK (status BETWEEN 1 AND 2),
    CONSTRAINT chk_identity_verifications_provider_user_id_non_empty CHECK (provider_user_id <> '')
);

COMMENT ON TABLE identity_verifications IS 'Account-level 本人確認 (IdentityVerification) results. One row per (user, verification attempt); the active invariant (at most one ACTIVE row per provider_user_id) is enforced by the partial unique index.';
COMMENT ON COLUMN identity_verifications.id IS 'Unique IdentityVerification identifier (UUIDv7, application-generated).';
COMMENT ON COLUMN identity_verifications.user_id IS 'Reference to the user account this IdentityVerification is bound to.';
COMMENT ON COLUMN identity_verifications.method IS 'Verification method: 1=JPKI, 2=DRIVER_LICENCE.';
COMMENT ON COLUMN identity_verifications.provider_user_id IS 'The verification provider''s ID for the user (Pocket Sign person key, User.id, scoped to Liverty Music''s account at the provider). The only person-identifying datum stored; never the serial, never the 個人番号.';
COMMENT ON COLUMN identity_verifications.dedupe_strength IS 'Dedupe guarantee strength: 1=STRONG (JPKI, stable per-person key), 2=WEAK (driver licence, document-scoped key).';
COMMENT ON COLUMN identity_verifications.verify_time IS 'Timestamp when the verification was established.';
COMMENT ON COLUMN identity_verifications.status IS 'Freshness lifecycle: 1=ACTIVE (current), 2=NEEDS_REVERIFICATION (revoked/changed/expired per 現況確認).';

-- Partial unique index enforces the 1-person-1-active-account invariant.
CREATE UNIQUE INDEX IF NOT EXISTS uq_identity_verifications_active_provider_user_id
    ON identity_verifications(provider_user_id) WHERE status = 1;
COMMENT ON INDEX uq_identity_verifications_active_provider_user_id IS 'At most one ACTIVE IdentityVerification per verification provider person key. A second verified account for the same person is rejected here.';

CREATE INDEX IF NOT EXISTS idx_identity_verifications_user_id ON identity_verifications(user_id);
COMMENT ON INDEX idx_identity_verifications_user_id IS 'Optimizes lookup of a user''s active IdentityVerification.';

-- ============================================================
-- Ticket sales (organizer-authored first-come and lottery sales)
-- ============================================================

-- Ticket sales: one sale opportunity (受付) over the events of one Series. An
-- Organizer's sale (find_time IS NULL) has a verification requirement and
-- names the events it sells in ticket_sale_events; it sells every ticket stock
-- of those events. A discovered sale (find_time IS NOT NULL) belongs to a
-- Series without an Organizer, either names the events its pages say it is for
-- or is series_wide (the pages do not say, so it is for every event of its
-- Series, one added later too), and is only reported to fans.
-- Every sale has a name, a time zone and an end time. Re-discovery converges on
-- (series_id, method, sale start date in the sale's time zone).
CREATE TABLE IF NOT EXISTS ticket_sales (
    id                       UUID        PRIMARY KEY,
    series_id                UUID        NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    name                     TEXT        NOT NULL,
    method                   SMALLINT    NOT NULL,
    time_zone                  TEXT        NOT NULL,
    local_start_time           TIMESTAMP   NOT NULL,
    local_end_time             TIMESTAMP   NOT NULL,
    verification_requirement SMALLINT    NOT NULL DEFAULT 0,
    find_time            TIMESTAMPTZ,
    sale_start_local_date    DATE GENERATED ALWAYS AS (local_start_time::date) STORED,
    result_date              DATE,
    series_wide              BOOLEAN     NOT NULL DEFAULT false,
    CONSTRAINT chk_ticket_sales_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_ticket_sales_name_len CHECK (char_length(name) BETWEEN 1 AND 100),
    CONSTRAINT chk_ticket_sales_method CHECK (method IN (1, 2)),
    CONSTRAINT chk_ticket_sales_window CHECK (local_end_time > local_start_time),
    CONSTRAINT chk_ticket_sales_whole_minutes CHECK (extract(second FROM local_start_time) = 0 AND extract(second FROM local_end_time) = 0),
    CONSTRAINT chk_ticket_sales_verification_requirement CHECK (verification_requirement BETWEEN 0 AND 2),
    CONSTRAINT chk_ticket_sales_discovered CHECK (find_time IS NULL OR verification_requirement = 0),
    CONSTRAINT chk_ticket_sales_result_date CHECK (result_date IS NULL OR (find_time IS NOT NULL AND method = 2 AND result_date >= local_end_time::date)),
    CONSTRAINT chk_ticket_sales_series_wide CHECK (NOT series_wide OR find_time IS NOT NULL)
);

COMMENT ON TABLE ticket_sales IS 'One sale opportunity (受付) over the events of one Series: a name, an allocation method and a window. An Organizer''s sale (find_time NULL) also has a verification requirement and names its events in ticket_sale_events; it sells every ticket stock of those events. A discovered sale (find_time set) belongs to a Series without an Organizer, either names the events its pages say it is for or is series-wide (series_wide), a sale for every event of its Series, and is only reported to fans. A closed Organizer''s lottery is drawn once none of its lottery entries is Entered.';
COMMENT ON COLUMN ticket_sales.id IS 'Unique ticket sale identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN ticket_sales.series_id IS 'The Series whose events the sale offers tickets for';
COMMENT ON COLUMN ticket_sales.name IS 'Sale name shown to fans and Organizers (1-100 characters), e.g. ファンクラブ先行 or 一般発売; a discovered sale takes the name its page gives it';
COMMENT ON COLUMN ticket_sales.method IS 'Allocation method: 1=FirstCome, 2=Lottery';
COMMENT ON COLUMN ticket_sales.time_zone IS 'IANA time zone the sale''s window is read in: on an Organizer''s sale one of the time zones of its events'' venues, on a discovered sale the zone its page states or its series'' venues share';
COMMENT ON COLUMN ticket_sales.local_start_time IS 'Wall-clock time the sale opens, in whole minutes, read in time_zone; the instant is computed by the application';
COMMENT ON COLUMN ticket_sales.local_end_time IS 'Wall-clock time the sale closes, read in time_zone; after local_start_time. On an Organizer''s sale 1 to 14 days after the start for a lottery, and no later than the start of every event the sale covers (checked by the application)';
COMMENT ON COLUMN ticket_sales.verification_requirement IS '本人確認 requirement: 0=NONE (any fan), 1=VERIFIED_ANY (an Active IdentityVerification is required), 2=JPKI_ONLY (a JPKI-backed IdentityVerification is required); always 0 on a discovered sale';
COMMENT ON COLUMN ticket_sales.find_time IS 'When discovery first stored the sale; set on insert and never updated. NULL exactly on an Organizer''s sale. The reminder scan uses it as the first-sight guard: a stage whose anchor is before find_time is not sent.';
COMMENT ON COLUMN ticket_sales.sale_start_local_date IS 'Calendar date of local_start_time in the sale''s time zone; part of the discovered-sale convergence key';
COMMENT ON COLUMN ticket_sales.result_date IS 'Calendar day (a date without a zone) on which a discovered lottery''s results are announced, as its pages state it; no earlier than the local date of local_end_time. NULL when the pages do not state it, and always NULL on a first-come sale and on an Organizer''s sale. Anchors the RESULT_DAY reminder.';
COMMENT ON COLUMN ticket_sales.series_wide IS 'True when the sale is for every event of its Series, one added later too: a discovered sale whose pages do not say which events it is for. Such a sale names no event in ticket_sale_events, and a sale that names events is never series-wide. Always false on an Organizer''s sale. Never changed by deleting or merging an event: a discovered sale that names no event and is not series-wide is for no event.';

CREATE INDEX IF NOT EXISTS idx_ticket_sales_series_id ON ticket_sales(series_id);
COMMENT ON INDEX idx_ticket_sales_series_id IS 'Optimizes listing the sales of a Series';

CREATE UNIQUE INDEX IF NOT EXISTS uq_ticket_sales_discovered_convergence
    ON ticket_sales(series_id, method, sale_start_local_date) WHERE find_time IS NOT NULL;
COMMENT ON INDEX uq_ticket_sales_discovered_convergence IS 'One discovered sale per (series, method, start date in the sale''s time zone): re-discovery updates it in place. Partial, so an Organizer may open two sales of one Series on the same day for different events. Upserts infer it with ON CONFLICT (series_id, method, sale_start_local_date) WHERE find_time IS NOT NULL.';

-- Ticket sale events: the events a ticket sale is for. An Organizer's sale
-- sells every ticket stock of these events, including a stock created while it
-- runs; a discovered sale names the events its pages say it is for, or none
-- (series-wide, or left for no event when the events it named are gone).
CREATE TABLE IF NOT EXISTS ticket_sale_events (
    ticket_sale_id UUID NOT NULL REFERENCES ticket_sales(id) ON DELETE CASCADE,
    event_id       UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    PRIMARY KEY (ticket_sale_id, event_id)
);

COMMENT ON TABLE ticket_sale_events IS 'The events a ticket sale is for, each an event of the sale''s Series (checked by the application): the events an Organizer''s sale sells, at least one per Organizer''s sale, and the events a discovered sale''s pages say it is for. A series-wide discovered sale names none; a discovered sale that names none and is not series-wide is for no event.';
COMMENT ON COLUMN ticket_sale_events.ticket_sale_id IS 'The sale, an Organizer''s or a discovered one';
COMMENT ON COLUMN ticket_sale_events.event_id IS 'An event the sale is for; on an Organizer''s sale every ticket stock of it is sold by the sale';

CREATE INDEX IF NOT EXISTS idx_ticket_sale_events_event_id ON ticket_sale_events(event_id);
COMMENT ON INDEX idx_ticket_sale_events_event_id IS 'Optimizes listing the sales of an event';

-- Ticket sale reminders sent-log
-- Tracks which reminder stages have already been sent to each user for a
-- ticket sale. UNIQUE (user_id, ticket_sale_id, stage) prevents double-send.
CREATE TABLE IF NOT EXISTS ticket_sale_reminders (
    id UUID PRIMARY KEY,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    ticket_sale_id UUID NOT NULL REFERENCES ticket_sales(id) ON DELETE CASCADE,
    stage SMALLINT NOT NULL,
    send_time TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_ticket_sale_reminders UNIQUE (user_id, ticket_sale_id, stage),
    CONSTRAINT chk_ticket_sale_reminders_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_ticket_sale_reminders_stage CHECK (stage IN (1, 2))
);

COMMENT ON TABLE ticket_sale_reminders IS 'Sent-log for ticket sale reminder notifications, for discovered and Organizer''s sales alike. UNIQUE (user_id, ticket_sale_id, stage) prevents duplicate dispatches.';
COMMENT ON COLUMN ticket_sale_reminders.id IS 'Unique reminder record identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN ticket_sale_reminders.user_id IS 'Reference to the user who received the reminder';
COMMENT ON COLUMN ticket_sale_reminders.ticket_sale_id IS 'Reference to the ticket sale this reminder relates to';
COMMENT ON COLUMN ticket_sale_reminders.stage IS 'Reminder stage: 1=APPLY_OPEN (at the start for a lottery, 30 minutes before it for a first-come sale), 2=APPLY_CLOSE_24H (24h before the end, lottery only). 3 (APPLY_CLOSE_1H) and 4 (RESULT_DAY) are not used.';
COMMENT ON COLUMN ticket_sale_reminders.send_time IS 'Timestamp when the reminder was dispatched';

CREATE INDEX IF NOT EXISTS idx_ticket_sale_reminders_ticket_sale_id ON ticket_sale_reminders(ticket_sale_id);
COMMENT ON INDEX idx_ticket_sale_reminders_ticket_sale_id IS 'Optimizes lookup of all reminder records for a ticket sale';

-- Ticket sale searches
-- Records when each series was last searched for published ticket sales, so
-- discovery searches a series at most once per interval whether or not it
-- found anything.
CREATE TABLE IF NOT EXISTS ticket_sale_searches (
    series_id UUID PRIMARY KEY REFERENCES series(id) ON DELETE CASCADE,
    search_time TIMESTAMPTZ NOT NULL
);

COMMENT ON TABLE ticket_sale_searches IS 'When each series was last searched for published ticket sales. One row per series.';
COMMENT ON COLUMN ticket_sale_searches.series_id IS 'The series that was searched';
COMMENT ON COLUMN ticket_sale_searches.search_time IS 'When the series was last searched successfully';

-- Seat types: a kind of ticket (席種) a Series sells, with its name and price.
-- Neither changes once it is created.
CREATE TABLE IF NOT EXISTS seat_types (
    id        UUID   PRIMARY KEY,
    series_id UUID   NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    name      TEXT   NOT NULL,
    price     BIGINT NOT NULL,
    CONSTRAINT chk_seat_types_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_seat_types_name_len CHECK (char_length(name) BETWEEN 1 AND 50),
    CONSTRAINT chk_seat_types_price CHECK (price BETWEEN 1 AND 1000000),
    CONSTRAINT uq_seat_types_series_name UNIQUE (series_id, name)
);

COMMENT ON TABLE seat_types IS 'A kind of ticket (席種) a Series sells, such as S席 or オールスタンディング: a name and the price of one ticket. Neither changes once it is created; a different price is a different seat type.';
COMMENT ON COLUMN seat_types.id IS 'Unique seat type identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN seat_types.series_id IS 'The Series that sells the seat type';
COMMENT ON COLUMN seat_types.name IS 'Name shown to fans and Organizers (1-50 characters), e.g. S席; unique within the Series';
COMMENT ON COLUMN seat_types.price IS 'Price of one ticket in yen, tax-inclusive (税込): the face value of its tickets, 1 to 1,000,000';

-- Ticket stocks: the tickets of one seat type for one event. Every sale of the
-- event sells from it. The sold and held counts are aggregated from its orders
-- under this row's lock; no counter is stored.
CREATE TABLE IF NOT EXISTS ticket_stocks (
    id           UUID    PRIMARY KEY,
    event_id     UUID    NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    seat_type_id UUID    NOT NULL REFERENCES seat_types(id),
    quantity     INTEGER NOT NULL,
    CONSTRAINT chk_ticket_stocks_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_ticket_stocks_quantity CHECK (quantity >= 1),
    CONSTRAINT uq_ticket_stocks_event_seat_type UNIQUE (event_id, seat_type_id)
);

COMMENT ON TABLE ticket_stocks IS 'The tickets of one seat type for one event, shared by every sale of the event. Its event, seat type and quantity never change. The sold count (Paid and Refunded orders, and Pending orders whose checkout is Committed or whose lottery entry is Won) and the held count (Pending orders whose checkout is holding) are aggregated from orders; every path that changes them first locks this row (SELECT ... FOR UPDATE).';
COMMENT ON COLUMN ticket_stocks.id IS 'Unique ticket stock identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN ticket_stocks.event_id IS 'The event the tickets admit to; an event of the seat type''s Series (checked by the application)';
COMMENT ON COLUMN ticket_stocks.seat_type_id IS 'The seat type of the tickets; a seat type cannot be deleted while a stock uses it (NO ACTION rather than RESTRICT, so deleting a Series removes its stocks through its events and its seat types in one statement)';
COMMENT ON COLUMN ticket_stocks.quantity IS 'Tickets in the stock, at least 1; never changes';

CREATE INDEX IF NOT EXISTS idx_ticket_stocks_seat_type_id ON ticket_stocks(seat_type_id);
COMMENT ON INDEX idx_ticket_stocks_seat_type_id IS 'Optimizes the foreign key check of a seat type delete';

-- Card authorizations: the platform's record of the authorization on a fan's
-- card for one purchase; the payment provider holds the rest.
CREATE TABLE IF NOT EXISTS card_authorizations (
    id                             UUID        PRIMARY KEY,
    provider_card_authorization_id TEXT        NOT NULL,
    expire_time                      TIMESTAMPTZ,
    CONSTRAINT chk_card_authorizations_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_card_authorizations_provider_id CHECK (char_length(provider_card_authorization_id) BETWEEN 1 AND 255)
);
COMMENT ON TABLE card_authorizations IS 'The platform''s record of a card authorization on a fan''s card for the amount of one purchase (a checkout, a lottery entry or a resale entry). The purchase, amount, card brand and status are read from the payment provider; this row gives it a platform id and keeps the expiry a resale draw reads.';
COMMENT ON COLUMN card_authorizations.id IS 'Unique card authorization identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN card_authorizations.provider_card_authorization_id IS 'The payment provider''s ID for the card authorization (Stripe pi_...); unique';
COMMENT ON COLUMN card_authorizations.expire_time IS 'When the authorized amount can no longer be charged (Stripe capture_before). NULL until recorded; recorded when a resale entry is made from the card authorization, since only the resale draw reads it';

CREATE UNIQUE INDEX IF NOT EXISTS uq_card_authorizations_provider_id ON card_authorizations(provider_card_authorization_id);
COMMENT ON INDEX uq_card_authorizations_provider_id IS 'One record per payment provider card authorization; the lookup of a provider notice';

-- Orders: one fan's application for tickets of one ticket stock and, once its
-- payment is captured, the purchase record. Created Pending when the fan applies
-- through a lottery entry or a checkout, which names it; Paid when the payment
-- is captured and its tickets issued; Void when it will never be paid. Stores
-- only opaque provider references and display facets, never PAN/CVC/expiry
-- (PCI SAQ A).
CREATE TABLE IF NOT EXISTS orders (
    id                 UUID    PRIMARY KEY,
    user_id            UUID    NOT NULL,
    provider           SMALLINT NOT NULL,
    provider_payment_id TEXT,
    provider_payment_method_id TEXT NOT NULL DEFAULT '',
    card_brand         TEXT    NOT NULL DEFAULT '',
    card_last4         TEXT    NOT NULL DEFAULT '',
    status             SMALLINT NOT NULL,
    amount             BIGINT  NOT NULL,
    currency           TEXT    NOT NULL,
    pay_time             TIMESTAMPTZ,
    ticket_stock_id    UUID    NOT NULL REFERENCES ticket_stocks(id) ON DELETE RESTRICT,
    ticket_count       INTEGER NOT NULL,
    referral_code      TEXT,
    card_authorization_id UUID REFERENCES card_authorizations(id) ON DELETE RESTRICT,
    CONSTRAINT chk_orders_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_orders_provider CHECK (provider IN (1, 2)),
    CONSTRAINT chk_orders_status CHECK (status IN (1, 2, 4, 5)),
    CONSTRAINT chk_orders_amount_positive CHECK (amount > 0),
    CONSTRAINT chk_orders_currency_len CHECK (char_length(currency) = 3),
    CONSTRAINT chk_orders_ticket_count CHECK (ticket_count BETWEEN 1 AND 10),
    CONSTRAINT chk_orders_referral_code CHECK (referral_code ~ '^[a-z0-9-]{1,32}$'),
    CONSTRAINT chk_orders_provider_payment_id_not_empty CHECK (provider_payment_id IS NULL OR provider_payment_id <> ''),
    CONSTRAINT chk_orders_paid_payment_id CHECK ((status IN (1, 2)) = (provider_payment_id IS NOT NULL)),
    CONSTRAINT chk_orders_paid_pay_time CHECK ((status IN (1, 2)) = (pay_time IS NOT NULL)),
    CONSTRAINT chk_orders_paid_card_authorization CHECK (status NOT IN (1, 2) OR card_authorization_id IS NOT NULL)
);

COMMENT ON TABLE orders IS 'One fan''s application for tickets of one ticket stock and, once paid, its purchase record (status 1=Paid, 2=Refunded, 4=Pending, 5=Void). Created Pending by the lottery entry or checkout that names it; Paid when its payment is captured and its tickets issued; Void when it will never be paid. One order covers all tickets of its application.';
COMMENT ON COLUMN orders.id IS 'Unique order identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN orders.user_id IS 'The fan who applied for the tickets (no FK to survive user lifecycle independently)';
COMMENT ON COLUMN orders.provider IS 'Payment provider: 1=Stripe, 2=KOMOJU';
COMMENT ON COLUMN orders.provider_payment_id IS 'The payment provider''s ID for the captured payment (e.g. Stripe pi_...); set exactly on a Paid or Refunded order';
COMMENT ON COLUMN orders.provider_payment_method_id IS 'The payment provider''s ID for the payment method (e.g. Stripe pm_...), optional';
COMMENT ON COLUMN orders.card_brand IS 'Display-only card brand facet (e.g. visa); never the PAN';
COMMENT ON COLUMN orders.card_last4 IS 'Display-only last four digits; never the full PAN';
COMMENT ON COLUMN orders.status IS 'Order status: 1=Paid, 2=Refunded, 4=Pending (applied, not yet paid), 5=Void (never paid). 3 was Failed and is unused';
COMMENT ON COLUMN orders.amount IS 'Total to pay in the currency smallest unit (yen total for JPY): the seat type price times ticket_count, fixed at creation';
COMMENT ON COLUMN orders.currency IS 'ISO 4217 currency code of amount (JPY for the MVP)';
COMMENT ON COLUMN orders.pay_time IS 'When the payment was captured and the order became Paid; set exactly on a Paid or Refunded order';
COMMENT ON COLUMN orders.ticket_stock_id IS 'The ticket stock the tickets are of, which gives their event and seat type';
COMMENT ON COLUMN orders.ticket_count IS 'Tickets applied for, a companion group: 1 to the per-account limit of the stock''s event';
COMMENT ON COLUMN orders.referral_code IS 'The referral code of the link the fan came from, from its ?ref=: 1 to 32 lowercase ASCII letters, digits or hyphens. NULL without a code; set at creation and never changed';
COMMENT ON COLUMN orders.card_authorization_id IS 'The card authorization on the fan''s card for the amount; NULL until the fan authorizes, then set once; unique';

CREATE INDEX IF NOT EXISTS idx_orders_user_id ON orders(user_id);
COMMENT ON INDEX idx_orders_user_id IS 'Optimizes listing a user''s orders and the tickets a user holds for an event';

CREATE INDEX IF NOT EXISTS idx_orders_ticket_stock_status ON orders(ticket_stock_id, status);
COMMENT ON INDEX idx_orders_ticket_stock_status IS 'Optimizes the sold and held counts of a ticket stock and the delete guard of a stock';

CREATE UNIQUE INDEX IF NOT EXISTS uq_orders_card_authorization_id ON orders(card_authorization_id) WHERE card_authorization_id IS NOT NULL;
COMMENT ON INDEX uq_orders_card_authorization_id IS 'At most one order per card authorization; the lookup of a lottery entry, checkout or resale entry by its card authorization';

CREATE UNIQUE INDEX IF NOT EXISTS uq_orders_provider_payment_id ON orders(provider_payment_id) WHERE provider_payment_id IS NOT NULL;
COMMENT ON INDEX uq_orders_provider_payment_id IS 'At most one order per captured payment; the lookup of the order a dispute is about';

-- Order refunds: the refund record of a Refunded order. A row exists exactly
-- for an order with status 2 (Refunded); Order.CommitRefund is its only writer
-- and stores it with the order's status in one transaction.
CREATE TABLE IF NOT EXISTS order_refunds (
    order_id           UUID        PRIMARY KEY REFERENCES orders(id) ON DELETE CASCADE,
    reason             SMALLINT    NOT NULL,
    amount             BIGINT      NOT NULL,
    provider_refund_id TEXT,
    refund_time          TIMESTAMPTZ NOT NULL,
    CONSTRAINT chk_order_refunds_reason CHECK (reason IN (1, 3)),
    CONSTRAINT chk_order_refunds_amount CHECK (amount >= 0),
    CONSTRAINT chk_order_refunds_provider_refund_id_not_empty CHECK (provider_refund_id IS NULL OR provider_refund_id <> '')
);

COMMENT ON TABLE order_refunds IS 'The refund of a Refunded order: why, how much and when. A row exists exactly for an order with status 2, written with that status by Order.CommitRefund and removed with the order';
COMMENT ON COLUMN order_refunds.order_id IS 'The Refunded order';
COMMENT ON COLUMN order_refunds.reason IS 'Refund reason: 1=Cancellation (the event was cancelled, 中止), 3=Dispute (the card issuer returned the money). 2 is retired';
COMMENT ON COLUMN order_refunds.amount IS 'Amount refunded to the fan''s card by the platform, in the order currency smallest unit: the price of the tickets still issued for a cancellation; 0 for a dispute or when every ticket was resold';
COMMENT ON COLUMN order_refunds.provider_refund_id IS 'The payment provider''s ID for the refund (e.g. Stripe "re_..."); NULL when the platform moved no money (a dispute, or every ticket resold)';
COMMENT ON COLUMN order_refunds.refund_time IS 'When the order was refunded';

-- Lottery entries: how one fan's order takes part in a lottery sale, made
-- Entered when the fan confirms an authorized card authorization. One entry per
-- order; one per (sale, event, user), checked by the application under the
-- fan's users row lock.
CREATE TABLE IF NOT EXISTS lottery_entries (
    id                     UUID     PRIMARY KEY,
    state                  SMALLINT NOT NULL,
    draw_position          BIGINT,
    order_id               UUID     NOT NULL REFERENCES orders(id) ON DELETE RESTRICT,
    ticket_sale_id         UUID     NOT NULL REFERENCES ticket_sales(id) ON DELETE RESTRICT,
    lost_reason            SMALLINT,
    CONSTRAINT chk_lottery_entries_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_lottery_entries_state CHECK (state IN (1, 2, 3)),
    CONSTRAINT chk_lottery_entries_lost_reason CHECK ((state = 3 AND lost_reason IN (1, 2, 3)) OR (state <> 3 AND lost_reason IS NULL))
);

COMMENT ON TABLE lottery_entries IS 'How one fan''s order takes part in an Organizer''s lottery sale, made Entered when the fan confirms an authorized card authorization; one per order and at most one per (sale, event of the order''s stock, user), checked by the application under the users row lock. State: 1=Entered, 2=Won, 3=Lost.';
COMMENT ON COLUMN lottery_entries.id IS 'Unique lottery entry identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN lottery_entries.state IS 'Lifecycle state: 1=Entered (card authorization in place), 2=Won (allocated by the draw; the order is Pending until charged, then Paid), 3=Lost (not allocated, the win was reverted because the card could not be charged, or the concert was cancelled before the charge; the order is Void)';
COMMENT ON COLUMN lottery_entries.draw_position IS 'Zero-based position in the draw shuffle of the sale''s entries for the order''s ticket stock. NULL until the draw runs; the draw order of the losers for official resale.';
COMMENT ON COLUMN lottery_entries.order_id IS 'The order the entry applies for: user, ticket stock, ticket count, referral code and card authorization; unique';
COMMENT ON COLUMN lottery_entries.lost_reason IS 'Why a Lost entry lost: 1=not drawn, 2=the card authorization could not be captured, 3=the concert was cancelled before the entry was charged. NULL unless state is 3 (Lost).';
COMMENT ON COLUMN lottery_entries.ticket_sale_id IS 'The lottery sale entered; a sale that names the event of the order''s ticket stock (checked by the application)';

CREATE UNIQUE INDEX IF NOT EXISTS uq_lottery_entries_order_id ON lottery_entries(order_id);
COMMENT ON INDEX uq_lottery_entries_order_id IS 'One lottery entry per order';

CREATE INDEX IF NOT EXISTS idx_lottery_entries_ticket_sale_state ON lottery_entries(ticket_sale_id, state);
COMMENT ON INDEX idx_lottery_entries_ticket_sale_state IS 'Optimizes listing a sale''s entries (draw batch load, stats, whether a closed lottery is drawn)';

-- Resale entries: a fan's official resale application, allocated by a daily
-- draw.
CREATE TABLE IF NOT EXISTS resale_entries (
    id                  UUID        PRIMARY KEY,
    order_id            UUID        NOT NULL REFERENCES orders(id) ON DELETE RESTRICT,
    state               SMALLINT    NOT NULL,
    lost_reason         SMALLINT,
    create_time          TIMESTAMPTZ NOT NULL,
    draw_time             TIMESTAMPTZ,
    withdraw_time         TIMESTAMPTZ,
    CONSTRAINT chk_resale_entries_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_resale_entries_state CHECK (state BETWEEN 1 AND 5),
    CONSTRAINT chk_resale_entries_lost_reason CHECK ((state = 3 AND lost_reason BETWEEN 1 AND 5) OR (state <> 3 AND lost_reason IS NULL)),
    CONSTRAINT chk_resale_entries_draw_time CHECK ((state IN (2, 3, 4)) = (draw_time IS NOT NULL)),
    CONSTRAINT chk_resale_entries_withdraw_time CHECK ((state = 5) = (withdraw_time IS NOT NULL))
);
COMMENT ON TABLE resale_entries IS 'One fan''s application, through its order, for official resale (公式リセール) tickets of a sold-out ticket stock, allocated all-or-nothing by a daily draw. At most one Entered entry per (user, event), checked by the application under the users row lock. State: 1=Entered, 2=Won, 3=Lost, 4=Lapsed, 5=Withdrawn.';
COMMENT ON COLUMN resale_entries.id IS 'Unique resale entry identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN resale_entries.order_id IS 'The order the entry applies for: user, ticket stock, ticket count, referral code and card authorization; unique';
COMMENT ON COLUMN resale_entries.state IS 'Lifecycle: 1=Entered (waiting for a draw), 2=Won (allocated listings; the order is Pending until charged, then Paid), 3=Lost (no ticket left at the last draw, concert cancelled, or a win that could not be charged; the order is Void), 4=Lapsed (the card authorization would expire within 24 hours of a draw; the order is Void), 5=Withdrawn (by the fan while Entered; the order is Void)';
COMMENT ON COLUMN resale_entries.lost_reason IS 'Why a Lost entry lost: 1=no ticket left at the last draw, 2=concert cancelled, 3=the card could not be charged after it won, 4=the payment was not completed before the show, 5=a listing allocated to it was cancelled after it was charged, so the charge was refunded. NULL unless state is 3 (Lost)';
COMMENT ON COLUMN resale_entries.create_time IS 'When the fan applied';
COMMENT ON COLUMN resale_entries.draw_time IS 'The draw that ended the entry: the draw it won, lost or lapsed at; set exactly when Won, Lost or Lapsed';
COMMENT ON COLUMN resale_entries.withdraw_time IS 'When the fan withdrew it; set exactly when Withdrawn';

CREATE UNIQUE INDEX IF NOT EXISTS uq_resale_entries_order_id ON resale_entries(order_id);
COMMENT ON INDEX uq_resale_entries_order_id IS 'One resale entry per order';

CREATE INDEX IF NOT EXISTS idx_resale_entries_entered ON resale_entries(order_id) WHERE state = 1;
COMMENT ON INDEX idx_resale_entries_entered IS 'Optimizes finding the Entered entries a draw takes part in and a fan''s Entered entry for an event';

-- Checkouts: how one fan's order is bought first come during a first-come
-- sale. A hold lasts exactly 15 minutes and is never extended. A charged
-- checkout (capture_time set) is never Expired or Released.
CREATE TABLE IF NOT EXISTS checkouts (
    id                        UUID        PRIMARY KEY,
    status                    SMALLINT    NOT NULL,
    hold_expire_time            TIMESTAMPTZ NOT NULL,
    commit_time                 TIMESTAMPTZ,
    capture_time                TIMESTAMPTZ,
    order_id                  UUID        NOT NULL REFERENCES orders(id) ON DELETE RESTRICT,
    ticket_sale_id            UUID        NOT NULL REFERENCES ticket_sales(id) ON DELETE RESTRICT,
    CONSTRAINT chk_checkouts_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_checkouts_status CHECK (status BETWEEN 1 AND 5),
    CONSTRAINT chk_checkouts_commit_time CHECK (status NOT IN (2, 3) OR commit_time IS NOT NULL),
    CONSTRAINT chk_checkouts_charged_never_ended CHECK (capture_time IS NULL OR status IN (2, 3)),
    CONSTRAINT chk_checkouts_completed_charged CHECK (status <> 3 OR capture_time IS NOT NULL)
);

COMMENT ON TABLE checkouts IS 'How one fan''s order is bought first come: during a first-come sale it holds the order''s tickets of its ticket stock for 15 minutes, then is committed, charged and completed, or expires or is released. Status 1=Held, 2=Committed, 3=Completed, 4=Expired, 5=Released.';
COMMENT ON COLUMN checkouts.id IS 'Unique checkout identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN checkouts.status IS 'Lifecycle: 1=Held, 2=Committed, 3=Completed, 4=Expired, 5=Released';
COMMENT ON COLUMN checkouts.hold_expire_time IS 'When the hold lapses: 15 minutes after the checkout started, never extended; a commit needs hold_expire_time > now';
COMMENT ON COLUMN checkouts.commit_time IS 'When the tickets were committed against the stock; kept when an uncharged commit is reverted';
COMMENT ON COLUMN checkouts.capture_time IS 'When the order''s card authorization was captured; set once, and a row with it is never Expired or Released';
COMMENT ON COLUMN checkouts.order_id IS 'The order the checkout buys: user, ticket stock, ticket count, amount, referral code and card authorization; unique';
COMMENT ON COLUMN checkouts.ticket_sale_id IS 'The first-come sale the checkout buys from; a sale that names the event of the order''s ticket stock (checked by the application)';

CREATE UNIQUE INDEX IF NOT EXISTS uq_checkouts_order_id ON checkouts(order_id);
COMMENT ON INDEX uq_checkouts_order_id IS 'One checkout per order';

CREATE INDEX IF NOT EXISTS idx_checkouts_ticket_sale_id ON checkouts(ticket_sale_id);
COMMENT ON INDEX idx_checkouts_ticket_sale_id IS 'Optimizes the ON DELETE RESTRICT check of a sale delete';

-- delete_ticket_stock(UUID) (TicketStock.Delete) is defined by hand-written
-- migrations only, latest 20261119090000_delete_ticket_stock_void_orders_only.sql:
-- Atlas Community cannot read functions from this file, so a function here
-- would stop `atlas migrate diff` from working without `atlas login`.
-- So is record_announcements(...), the only door the announcing roles have to
-- schema dbos: 20261223150000_create_record_announcements.sql.
-- And so are app.start_<workflow>, their helper and app.read_workflow_result,
-- through which API servers and jobs start workflows and read their results:
-- 20261227090000_create_start_workflow_functions.sql.

-- Tickets: account-bound covered tickets (特定興行入場券) issued when their order
-- becomes Paid. One order issues the N tickets of its companion group. The face
-- shows the user's current full name and phone number (users row), not a copy.
CREATE TABLE IF NOT EXISTS tickets (
    id                                UUID    PRIMARY KEY,
    order_id                          UUID    NOT NULL REFERENCES orders(id) ON DELETE RESTRICT,
    user_id                           UUID    NOT NULL,
    event_id                          UUID    NOT NULL REFERENCES events(id) ON DELETE RESTRICT,
    identity_verification_id          UUID,
    resale_without_consent_prohibited BOOLEAN NOT NULL DEFAULT TRUE,
    status                            SMALLINT NOT NULL,
    issue_time                          TIMESTAMPTZ NOT NULL,
    admit_time                          TIMESTAMPTZ,
    CONSTRAINT chk_tickets_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_tickets_status CHECK (status IN (1, 2)),
    CONSTRAINT chk_tickets_resale_prohibited CHECK (resale_without_consent_prohibited = TRUE)
);

COMMENT ON TABLE tickets IS 'Account-bound covered tickets (特定興行入場券) issued when their order becomes Paid. Each carries the three covered-ticket conditions: resale-without-consent prohibited, date/venue+eligible-person (event_id + user_id, whose current full name and phone number the face shows), and bound 本人確認.';
COMMENT ON COLUMN tickets.id IS 'Unique ticket identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN tickets.order_id IS 'The order that issued this ticket';
COMMENT ON COLUMN tickets.user_id IS 'The account the ticket is bound to; never changes (official resale voids the ticket and issues a new one)';
COMMENT ON COLUMN tickets.event_id IS 'The event this ticket admits to (supplies the covered-ticket face date/venue)';
COMMENT ON COLUMN tickets.identity_verification_id IS 'The IdentityVerification the ticket is bound to when its sale required verification; NULL otherwise. No FK so privacy deletion of an IdentityVerification is independent.';
COMMENT ON COLUMN tickets.resale_without_consent_prohibited IS 'Covered-ticket condition (i): always true (enforced by CHECK) so every issued ticket qualifies as a 特定興行入場券';
COMMENT ON COLUMN tickets.status IS 'Ticket status: 1=Issued, 2=Voided (on refund)';
COMMENT ON COLUMN tickets.issue_time IS 'When the ticket was issued (= the order capture/issuance time)';
COMMENT ON COLUMN tickets.admit_time IS 'When the ticket was admitted at the venue; NULL until admitted. Set once together with its admissions row (conditional update on this row) and kept when the ticket is later voided.';

CREATE INDEX IF NOT EXISTS idx_tickets_order_id ON tickets(order_id);
COMMENT ON INDEX idx_tickets_order_id IS 'Optimizes loading the tickets of an order';

CREATE INDEX IF NOT EXISTS idx_tickets_user_id ON tickets(user_id);
COMMENT ON INDEX idx_tickets_user_id IS 'Optimizes a user''s my-tickets view';

CREATE INDEX IF NOT EXISTS idx_tickets_event_id ON tickets(event_id);
COMMENT ON INDEX idx_tickets_event_id IS 'Optimizes per-event ticket lookups (check-in, cancellation)';

-- Resale listings: a fan's offer of one ticket for official resale (公式リセール)
-- at face value, after the ticket's ticket stock sold out, whether the ticket
-- was bought first come or won in a lottery.
CREATE TABLE IF NOT EXISTS resale_listings (
    id                  UUID        PRIMARY KEY,
    ticket_id           UUID        NOT NULL REFERENCES tickets(id) ON DELETE RESTRICT,
    user_id             UUID        NOT NULL,
    price               BIGINT      NOT NULL,
    status              SMALLINT    NOT NULL,
    create_time          TIMESTAMPTZ NOT NULL,
    sell_time             TIMESTAMPTZ,
    withdraw_time         TIMESTAMPTZ,
    provider_refund_id  TEXT,
    refund_time           TIMESTAMPTZ,
    ticket_stock_id     UUID        NOT NULL REFERENCES ticket_stocks(id) ON DELETE RESTRICT,
    resale_entry_id     UUID        REFERENCES resale_entries(id) ON DELETE SET NULL,
    CONSTRAINT chk_resale_listings_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_resale_listings_price CHECK (price BETWEEN 1 AND 1000000),
    CONSTRAINT chk_resale_listings_status CHECK (status BETWEEN 1 AND 4),
    CONSTRAINT chk_resale_listings_sold_time CHECK ((status = 2) = (sell_time IS NOT NULL)),
    CONSTRAINT chk_resale_listings_withdraw_time CHECK ((status = 3) = (withdraw_time IS NOT NULL)),
    CONSTRAINT chk_resale_listings_refund_together CHECK ((provider_refund_id IS NULL) = (refund_time IS NULL)),
    CONSTRAINT chk_resale_listings_refund_when_sold CHECK (refund_time IS NULL OR status = 2),
    CONSTRAINT chk_resale_listings_provider_refund_id_not_empty CHECK (provider_refund_id IS NULL OR provider_refund_id <> '')
);

COMMENT ON TABLE resale_listings IS 'A fan''s offer of one ticket for official resale (公式リセール) at face value. Status 1=Listed, 2=Sold, 3=Withdrawn, 4=Cancelled. A Listed listing allocated to a Won resale entry is being sold: its ticket admits no one. Expired is derived when read (Listed at or after 4 hours before the event start and not being sold) and never stored. The resale fee (10% of price, rounded down) and the refund amount (price minus fee) are derived from price.';
COMMENT ON COLUMN resale_listings.id IS 'Unique listing identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN resale_listings.ticket_id IS 'The ticket offered; its order (tickets.order_id) is the one whose charge the user is refunded from';
COMMENT ON COLUMN resale_listings.user_id IS 'The fan offering it: the ticket''s user (no FK, as for checkouts.user_id)';
COMMENT ON COLUMN resale_listings.price IS 'Face value in yen, tax-inclusive (税込): the price of the ticket stock''s seat type';
COMMENT ON COLUMN resale_listings.status IS 'Lifecycle: 1=Listed, 2=Sold, 3=Withdrawn, 4=Cancelled';
COMMENT ON COLUMN resale_listings.create_time IS 'When the fan listed the ticket';
COMMENT ON COLUMN resale_listings.sell_time IS 'When another fan''s order bought it; set exactly when Sold';
COMMENT ON COLUMN resale_listings.withdraw_time IS 'When the fan withdrew it; set exactly when Withdrawn';
COMMENT ON COLUMN resale_listings.provider_refund_id IS 'The payment provider''s ID for the refund of the refund amount to the listing''s user (e.g. Stripe "re_..."); set once together with refund_time';
COMMENT ON COLUMN resale_listings.refund_time IS 'When the listing''s user was refunded; set once together with provider_refund_id';
COMMENT ON COLUMN resale_listings.resale_entry_id IS 'The resale entry a draw allocated the listing to; NULL until allocated. A listing whose entry is Lost is free for the next draw again';
COMMENT ON COLUMN resale_listings.ticket_stock_id IS 'The ticket stock the ticket is of (ticket → order → ticket stock), resolved when listed';

CREATE UNIQUE INDEX IF NOT EXISTS uq_resale_listings_listed_ticket ON resale_listings(ticket_id) WHERE status = 1;
COMMENT ON INDEX uq_resale_listings_listed_ticket IS 'At most one Listed listing per ticket: a concurrent second listing loses with a unique violation';

CREATE INDEX IF NOT EXISTS idx_resale_listings_ticket_id ON resale_listings(ticket_id);
COMMENT ON INDEX idx_resale_listings_ticket_id IS 'Optimizes finding a ticket''s listings in any status and the foreign key check of a ticket delete';

CREATE INDEX IF NOT EXISTS idx_resale_listings_listed_by_ticket_stock ON resale_listings(ticket_stock_id, create_time) WHERE status = 1;
COMMENT ON INDEX idx_resale_listings_listed_by_ticket_stock IS 'Optimizes listing the open listings of a ticket stock, oldest first';

CREATE INDEX IF NOT EXISTS idx_resale_listings_resale_entry_id ON resale_listings(resale_entry_id) WHERE resale_entry_id IS NOT NULL;
COMMENT ON INDEX idx_resale_listings_resale_entry_id IS 'Optimizes finding the listings allocated to an entry and the foreign key check of an entry delete';

CREATE INDEX IF NOT EXISTS idx_resale_listings_user_id ON resale_listings(user_id, create_time);
COMMENT ON INDEX idx_resale_listings_user_id IS 'Optimizes a fan''s listings, newest first';


-- ============================================================
-- Settlement / payout tables (ticket-settlement-and-payout)
-- ============================================================

-- Payout accounts: the payment provider's ID for each Organizer's
-- payout account at the payment provider (Stripe). One row per
-- Organizer; the platform provisions the account as a recipient (transfers
-- capability only, never card_payments) with losses_collector = application
-- so the platform absorbs negative balances.
CREATE TABLE IF NOT EXISTS payout_accounts (
    organizer_id    UUID    PRIMARY KEY REFERENCES organizers(id) ON DELETE CASCADE,
    provider_account_id TEXT NOT NULL,
    status          SMALLINT NOT NULL,
    provision_time  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    status_sync_time TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_payout_accounts_provider_account_id_not_empty CHECK (provider_account_id <> ''),
    CONSTRAINT chk_payout_accounts_status CHECK (status IN (1, 2, 3))
);

COMMENT ON TABLE payout_accounts IS 'The Organizer''s payout account at the payment provider (for example a Stripe account, Accounts v2, transfers capability only). One row per Organizer. status: 1=Pending (payout account verification in progress), 2=Active (eligible for payout), 3=Restricted (capability disabled).';
COMMENT ON COLUMN payout_accounts.organizer_id IS 'The Organizer that owns this payout-recipient account (1:1 with organizers)';
COMMENT ON COLUMN payout_accounts.provider_account_id IS 'The payment provider''s ID for the payout account (e.g. Stripe "acct_..."); meaningful only to the provider';
COMMENT ON COLUMN payout_accounts.status IS 'Payout-onboarding readiness: 1=Pending, 2=Active, 3=Restricted. Eligibility = status 2 only.';
COMMENT ON COLUMN payout_accounts.provision_time IS 'When the payout account was first provisioned at the payment provider';
COMMENT ON COLUMN payout_accounts.status_sync_time IS 'When the capability status was last refreshed from the payment provider';

-- Settlements: one payout record per Order. Tracks the lifecycle of the
-- Organizer's net share (held on the platform balance until the release gate
-- passes) and the Transfer references that pay it out. The platform fee is the
-- un-transferred remainder — it is NOT a split row.
CREATE TABLE IF NOT EXISTS settlements (
    id            UUID    PRIMARY KEY,
    order_id      UUID    NOT NULL REFERENCES orders(id) ON DELETE RESTRICT,
    organizer_id  UUID    NOT NULL,
    event_id      UUID    NOT NULL REFERENCES events(id) ON DELETE RESTRICT,
    provider_charge_id TEXT,
    status        SMALLINT NOT NULL,
    release_time    TIMESTAMPTZ,
    create_time    TIMESTAMPTZ NOT NULL,
    release_claim  UUID,
    CONSTRAINT chk_settlements_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_settlements_status CHECK (status IN (1, 2, 3, 4)),
    CONSTRAINT chk_settlements_releasing_claim CHECK (status <> 4 OR release_claim IS NOT NULL),
    CONSTRAINT chk_settlements_provider_charge_id_not_empty CHECK (provider_charge_id IS NULL OR provider_charge_id <> '')
);

COMMENT ON TABLE settlements IS 'Payout record for one Order. Holds the captured platform charge until the release gate passes (the event''s start + dispute buffer), then tracks the Transfer(s) that pay out the Organizer net share. Platform fee = un-transferred remainder (no fee split row). status: 1=Held, 2=Released, 3=Reversed, 4=Releasing.';
COMMENT ON COLUMN settlements.id IS 'Unique settlement identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN settlements.order_id IS 'The Order this settlement pays out; one settlement per order (unique index)';
COMMENT ON COLUMN settlements.organizer_id IS 'The Organizer that receives the payout. Stored denormalized so the sweeper avoids joining through the order''s ticket stock → event → series.';
COMMENT ON COLUMN settlements.event_id IS 'The event this settlement gates on. Stored denormalized so the release-gate check finds the event''s start without extra joins.';
COMMENT ON COLUMN settlements.provider_charge_id IS 'The payment provider''s ID for the charge (e.g. Stripe "ch_...") resolved from the Order''s provider payment ID at payout time. NULL until resolved. Used as source_transaction on each Transfer.';
COMMENT ON COLUMN settlements.status IS 'Settlement lifecycle: 1=Held (gate not passed), 2=Released (Transfer(s) created), 3=Reversed (transfer_reversal clawback applied), 4=Releasing (a release claimed it and is paying it out)';
COMMENT ON COLUMN settlements.release_time IS 'When the settlement was released (Transfer(s) created). NULL while Held or Releasing.';
COMMENT ON COLUMN settlements.release_claim IS 'The release that claimed the settlement (UUIDv7); set while Releasing, kept once Released, NULL otherwise';
COMMENT ON COLUMN settlements.create_time IS 'When this settlement row was created (= Order issuance time for the initial Held row)';

CREATE UNIQUE INDEX IF NOT EXISTS uq_settlements_order_id ON settlements(order_id);
COMMENT ON INDEX uq_settlements_order_id IS 'One settlement per Order — the payout idempotency guard; a duplicate insert raises unique_violation.';

CREATE INDEX IF NOT EXISTS idx_settlements_status ON settlements(status);
COMMENT ON INDEX idx_settlements_status IS 'Optimizes the payout sweeper''s ListHeld scan (WHERE status = 1)';

CREATE INDEX IF NOT EXISTS idx_settlements_organizer_id ON settlements(organizer_id);
COMMENT ON INDEX idx_settlements_organizer_id IS 'Optimizes listing an Organizer''s settlements for the console';

CREATE INDEX IF NOT EXISTS idx_settlements_event_id ON settlements(event_id);
COMMENT ON INDEX idx_settlements_event_id IS 'Optimizes the blocker check and the deletes of an event removal';

-- Disputes: one row per dispute a card issuer opened against an Order's
-- captured payment. One payment can carry more than one.
CREATE TABLE IF NOT EXISTS disputes (
    id                           UUID        PRIMARY KEY,
    order_id                     UUID        NOT NULL REFERENCES orders(id) ON DELETE RESTRICT,
    provider_dispute_id          TEXT        NOT NULL,
    inquiry                      BOOLEAN     NOT NULL,
    reason                       SMALLINT    NOT NULL,
    amount                       BIGINT      NOT NULL,
    status                       SMALLINT    NOT NULL,
    evidence_due_time            TIMESTAMPTZ,
    open_time                    TIMESTAMPTZ NOT NULL,
    settle_time                  TIMESTAMPTZ,
    provider_payout_reversal_ids TEXT[]      NOT NULL DEFAULT '{}',
    CONSTRAINT chk_disputes_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_disputes_provider_dispute_id_length CHECK (char_length(provider_dispute_id) BETWEEN 1 AND 255),
    CONSTRAINT chk_disputes_reason CHECK (reason BETWEEN 1 AND 8),
    CONSTRAINT chk_disputes_amount_positive CHECK (amount > 0),
    CONSTRAINT chk_disputes_status CHECK (status BETWEEN 1 AND 5),
    CONSTRAINT chk_disputes_settle_time CHECK (settle_time IS NULL OR status IN (3, 5))
);

COMMENT ON TABLE disputes IS 'A cardholder''s claim, filed through their card issuer, against the captured payment of an Order. status: 1=Open, 2=Contested, 3=Accepted, 4=Won, 5=Lost. An Order with an open (1, 2) or unsettled (3, 5 without settle_time) dispute is disputed: no payout, resale or cancellation refund.';
COMMENT ON COLUMN disputes.id IS 'Unique dispute identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN disputes.order_id IS 'The Order whose payment is disputed; one Order can have several disputes';
COMMENT ON COLUMN disputes.provider_dispute_id IS 'The payment provider''s ID for the dispute (e.g. Stripe "du_..."); meaningful only to the provider';
COMMENT ON COLUMN disputes.inquiry IS 'Whether the issuer has only asked for information, with no money taken back; only changes from true to false, when the inquiry escalates';
COMMENT ON COLUMN disputes.reason IS 'What the cardholder claims: 1=Fraud, 2=NotReceived, 3=Unrecognized, 4=CreditNotProcessed, 5=Duplicate, 6=Other, 7=NotAsDescribed, 8=Compliance';
COMMENT ON COLUMN disputes.amount IS 'The disputed amount in whole yen; may differ from the Order''s amount';
COMMENT ON COLUMN disputes.status IS 'Lifecycle: 1=Open, 2=Contested, 3=Accepted, 4=Won, 5=Lost';
COMMENT ON COLUMN disputes.evidence_due_time IS 'The last moment the payment provider accepts evidence; NULL when it accepts none; replaced when an inquiry escalates';
COMMENT ON COLUMN disputes.open_time IS 'When the card issuer opened the dispute';
COMMENT ON COLUMN disputes.settle_time IS 'When the money outcome of a Lost or Accepted dispute was applied; NULL until then, and always for a Won one';
COMMENT ON COLUMN disputes.provider_payout_reversal_ids IS 'The payment provider''s IDs for the claw-backs of the Organizer''s share made for this dispute alone (a partial dispute after the payout)';

CREATE UNIQUE INDEX IF NOT EXISTS uq_disputes_provider_dispute_id ON disputes(provider_dispute_id);
COMMENT ON INDEX uq_disputes_provider_dispute_id IS 'One Dispute per provider dispute, however often its notices are delivered';

CREATE INDEX IF NOT EXISTS idx_disputes_order_id ON disputes(order_id);
COMMENT ON INDEX idx_disputes_order_id IS 'Optimizes reading the disputes of an Order and the disputed check of a release, a resale and a delete';

-- Settlement splits: one row per payee per settlement. MVP = exactly one row
-- (the Organizer). The platform fee is the un-transferred remainder (no row).
-- Extensible to N payees (venue, artist) without a schema break.
CREATE TABLE IF NOT EXISTS settlement_splits (
    settlement_id          UUID    NOT NULL REFERENCES settlements(id) ON DELETE CASCADE,
    payee_organizer_id     UUID    NOT NULL,
    amount                 BIGINT  NOT NULL,
    provider_payout_id          TEXT,
    provider_payout_reversal_id TEXT,
    PRIMARY KEY (settlement_id, payee_organizer_id),
    CONSTRAINT chk_settlement_splits_amount_positive CHECK (amount > 0),
    CONSTRAINT chk_settlement_splits_provider_payout_id_not_empty CHECK (provider_payout_id IS NULL OR provider_payout_id <> ''),
    CONSTRAINT chk_settlement_splits_provider_payout_reversal_id_not_empty CHECK (provider_payout_reversal_id IS NULL OR provider_payout_reversal_id <> '')
);

COMMENT ON TABLE settlement_splits IS 'One payee share per settlement. MVP = one row per settlement (the Organizer). Extensible to N payees (venue, artist) by adding rows. The platform fee is the un-transferred remainder and has no row here.';
COMMENT ON COLUMN settlement_splits.settlement_id IS 'Reference to the parent settlement';
COMMENT ON COLUMN settlement_splits.payee_organizer_id IS 'Organizer that receives this split (no FK so payee lifecycle is independent of the settlement)';
COMMENT ON COLUMN settlement_splits.amount IS 'Net share in the Order currency smallest unit (whole yen for JPY). Must be positive.';
COMMENT ON COLUMN settlement_splits.provider_payout_id IS 'The payment provider''s ID for the payout (a Stripe Transfer, e.g. "tr_..."). NULL until the split is released.';
COMMENT ON COLUMN settlement_splits.provider_payout_reversal_id IS 'The payment provider''s ID for the payout reversal (a Stripe transfer reversal, e.g. "trr_..."). NULL unless reversed on a refund/dispute.';

-- Processed webhook events: idempotency table for inbound Stripe webhook
-- delivery. Each provider event id is recorded after successful processing so
-- that a duplicate delivery (Stripe retries on non-2xx or network failures)
-- is detected and skipped without re-applying the side effect.
CREATE TABLE IF NOT EXISTS processed_webhook_events (
    provider_event_id TEXT PRIMARY KEY,
    process_time      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

COMMENT ON TABLE processed_webhook_events IS 'Idempotency guard for Stripe webhook events. Each provider event id is recorded after the event is applied; a duplicate delivery is detected via EXISTS check and skipped. Covers charge.refunded, charge.dispute.created, transfer.reversed, payout.paid, and payout.failed event types.';
COMMENT ON COLUMN processed_webhook_events.provider_event_id IS 'Stripe event id (e.g. evt_...). Primary key — unique per event.';
COMMENT ON COLUMN processed_webhook_events.process_time IS 'Timestamp when this event was first applied.';

-- ============================================================
-- Ticket wallet and venue admission (ticket-wallet-and-checkin)
-- ============================================================

-- Wallet public keys: the public half of the key pair a fan's device created
-- for showing tickets. One row per user; registering another device's key
-- replaces the row in one upsert.
CREATE TABLE IF NOT EXISTS wallet_public_keys (
    user_id       UUID        PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    public_key    BYTEA       NOT NULL,
    register_time TIMESTAMPTZ NOT NULL,
    CONSTRAINT chk_wallet_public_keys_sec1_uncompressed CHECK (octet_length(public_key) = 65 AND get_byte(public_key, 0) = 4)
);

COMMENT ON TABLE wallet_public_keys IS 'Public key (ECDSA P-256) of the device a fan shows tickets from. One per user, replaced when another device registers; AdmissionCodes are verified against it.';
COMMENT ON COLUMN wallet_public_keys.user_id IS 'The user whose device created the key (one key per user)';
COMMENT ON COLUMN wallet_public_keys.public_key IS 'Uncompressed SEC1 point 0x04 || X || Y (65 bytes); validated as a P-256 curve point by the application';
COMMENT ON COLUMN wallet_public_keys.register_time IS 'When the device registered the key';

-- Scanners: one venue-staff device's right to admit fans to one event,
-- handed over as a link that carries its link token. Numbered per event in
-- issue order, numbers never reused. The link token itself is kept only while
-- the Scanner is unused (so the console can show its link); lookups go through
-- its SHA-256.
CREATE TABLE IF NOT EXISTS scanners (
    id               UUID        PRIMARY KEY,
    event_id         UUID        NOT NULL REFERENCES events(id) ON DELETE RESTRICT,
    number           INTEGER     NOT NULL,
    link_token       TEXT,
    link_token_hash  BYTEA       NOT NULL,
    bound_public_key BYTEA,
    status           SMALLINT    NOT NULL,
    bind_time         TIMESTAMPTZ,
    revoke_time       TIMESTAMPTZ,
    CONSTRAINT chk_scanners_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_scanners_number_positive CHECK (number >= 1),
    CONSTRAINT chk_scanners_status CHECK (status IN (1, 2, 3)),
    CONSTRAINT chk_scanners_link_token_hash_len CHECK (octet_length(link_token_hash) = 32),
    CONSTRAINT chk_scanners_link_token_only_unused CHECK (link_token IS NULL OR status = 1),
    CONSTRAINT chk_scanners_bound_key_sec1 CHECK (bound_public_key IS NULL OR (octet_length(bound_public_key) = 65 AND get_byte(bound_public_key, 0) = 4)),
    CONSTRAINT chk_scanners_bound_together CHECK ((bound_public_key IS NULL) = (bind_time IS NULL)),
    CONSTRAINT chk_scanners_unused_unbound CHECK (status <> 1 OR bound_public_key IS NULL),
    CONSTRAINT chk_scanners_in_use_bound CHECK (status <> 2 OR bound_public_key IS NOT NULL),
    CONSTRAINT chk_scanners_revoked_time CHECK ((status = 3) = (revoke_time IS NOT NULL)),
    CONSTRAINT uq_scanners_event_number UNIQUE (event_id, number),
    CONSTRAINT uq_scanners_link_token_hash UNIQUE (link_token_hash)
);

COMMENT ON TABLE scanners IS 'One venue-staff device''s right, issued by the Organizer, to admit fans to one event. Status 1=Unused, 2=InUse (bound to a device public key), 3=Revoked.';
COMMENT ON COLUMN scanners.id IS 'Unique scanner identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN scanners.event_id IS 'The one event the scanner admits to';
COMMENT ON COLUMN scanners.number IS 'Number within the event in issue order (shown as 受付1, 受付2 ...); never reused, assigned under a lock on the event row';
COMMENT ON COLUMN scanners.link_token IS 'The secret part of the scanner''s link, kept only while the scanner is unused so the Organizer can copy the link; cleared once bound or revoked';
COMMENT ON COLUMN scanners.link_token_hash IS 'SHA-256 of the link token (32 bytes); the only form a link token is looked up by';
COMMENT ON COLUMN scanners.bound_public_key IS 'Uncompressed SEC1 P-256 public key of the device the scanner is bound to; set once on first open';
COMMENT ON COLUMN scanners.status IS 'Lifecycle: 1=Unused, 2=InUse, 3=Revoked';
COMMENT ON COLUMN scanners.bind_time IS 'When a device first opened the scanner''s link';
COMMENT ON COLUMN scanners.revoke_time IS 'When the Organizer revoked the scanner';

-- Admissions: the permanent note that a ticket was let in. Written only in the
-- same statement as tickets.admit_time; at most one per ticket. Append-only.
CREATE TABLE IF NOT EXISTS admissions (
    ticket_id         UUID        PRIMARY KEY REFERENCES tickets(id) ON DELETE RESTRICT,
    event_id          UUID        NOT NULL REFERENCES events(id) ON DELETE RESTRICT,
    scanner_id        UUID        NOT NULL REFERENCES scanners(id) ON DELETE RESTRICT,
    admit_time       TIMESTAMPTZ NOT NULL
);

COMMENT ON TABLE admissions IS 'Append-only attendance evidence: a ticket let in at the venue, through which scanner and when. Written together with tickets.admit_time; never changed or removed, even when the ticket is later voided.';
COMMENT ON COLUMN admissions.ticket_id IS 'The ticket let in (at most one admission per ticket)';
COMMENT ON COLUMN admissions.event_id IS 'The event of the ticket';
COMMENT ON COLUMN admissions.scanner_id IS 'The scanner that scanned the ticket';
COMMENT ON COLUMN admissions.admit_time IS 'When the ticket was let in; equal to tickets.admit_time';

CREATE INDEX IF NOT EXISTS idx_admissions_scanner_id ON admissions(scanner_id);
COMMENT ON INDEX idx_admissions_scanner_id IS 'Supports the scanners foreign key and per-scanner admission lookups';

CREATE INDEX IF NOT EXISTS idx_admissions_event_id ON admissions(event_id);
COMMENT ON INDEX idx_admissions_event_id IS 'Supports the events foreign key and the blocker check and deletes of an event removal';

-- Rejected scans: the append-only note of a refused scan or of one refused
-- ticket in it. ticket_id is absent exactly for reason Forged. It carries no
-- foreign key: losing a rejection is acceptable while a failed batch would
-- lose all of them.
CREATE TABLE IF NOT EXISTS rejected_scans (
    id                UUID        PRIMARY KEY,
    event_id          UUID        NOT NULL REFERENCES events(id) ON DELETE RESTRICT,
    scanner_id        UUID        NOT NULL REFERENCES scanners(id) ON DELETE RESTRICT,
    ticket_id         UUID,
    reason            SMALLINT    NOT NULL,
    scan_time        TIMESTAMPTZ NOT NULL,
    CONSTRAINT chk_rejected_scans_id_uuidv7 CHECK (substring(id::text, 15, 1) = '7'),
    CONSTRAINT chk_rejected_scans_reason CHECK (reason IN (1, 2, 3, 5, 6, 7)),
    CONSTRAINT chk_rejected_scans_ticket_unless_forged CHECK ((reason = 1) = (ticket_id IS NULL))
);

COMMENT ON TABLE rejected_scans IS 'Append-only note of a refused scan (Forged, Expired, OtherEvent) or of one refused ticket in it (Voided, AlreadyAdmitted, BeingSold). Reason 1=Forged, 2=Expired, 3=OtherEvent, 5=Voided, 6=AlreadyAdmitted, 7=BeingSold (4 is retired).';
COMMENT ON COLUMN rejected_scans.id IS 'Unique rejected scan identifier (UUIDv7, application-generated)';
COMMENT ON COLUMN rejected_scans.event_id IS 'The event of the scanner that scanned';
COMMENT ON COLUMN rejected_scans.scanner_id IS 'The scanner that scanned';
COMMENT ON COLUMN rejected_scans.ticket_id IS 'The presented ticket the refusal is about; NULL exactly when the reason is Forged. No FK: a genuine code may present an id that is no ticket';
COMMENT ON COLUMN rejected_scans.reason IS 'Why it was refused: 1=Forged, 2=Expired, 3=OtherEvent, 5=Voided, 6=AlreadyAdmitted, 7=BeingSold (the ticket''s listing is being sold to another fan)';
COMMENT ON COLUMN rejected_scans.scan_time IS 'When the scan was decided';

CREATE INDEX IF NOT EXISTS idx_rejected_scans_event_id ON rejected_scans(event_id);
COMMENT ON INDEX idx_rejected_scans_event_id IS 'Supports per-event review of rejected scans and the events foreign key';

CREATE INDEX IF NOT EXISTS idx_rejected_scans_scanner_id ON rejected_scans(scanner_id);
COMMENT ON INDEX idx_rejected_scans_scanner_id IS 'Supports the scanners foreign key';

CREATE TABLE IF NOT EXISTS passkeys (
    provider_passkey_id TEXT        PRIMARY KEY,
    user_id             UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    aaguid              UUID        NOT NULL,
    create_time          TIMESTAMPTZ NOT NULL,
    name                TEXT,
    CONSTRAINT chk_passkeys_name_len CHECK (name IS NULL OR char_length(name) BETWEEN 1 AND 200),
    CONSTRAINT chk_passkeys_provider_passkey_id_not_empty CHECK (provider_passkey_id <> '')
);

COMMENT ON TABLE passkeys IS 'The platform''s record of a passkey registered for a user at the identity provider (Zitadel), written from the identity provider''s passkey added and removed notices. The identity provider remains the authority on which passkeys exist; a passkey registered before records were kept, or whose notice was lost, has no row';
COMMENT ON COLUMN passkeys.provider_passkey_id IS 'The identity provider''s id for the passkey (Zitadel webAuthNTokenId)';
COMMENT ON COLUMN passkeys.user_id IS 'The user the passkey signs in to';
COMMENT ON COLUMN passkeys.aaguid IS 'Identifier of the passkey provider model that made the passkey; all zeros when the provider does not reveal itself';
COMMENT ON COLUMN passkeys.name IS 'The label the identity provider gave the passkey, shown in the passkey email. NULL when the identity provider gave none or the row predates recording it.';
COMMENT ON COLUMN passkeys.create_time IS 'When the passkey finished registration at the identity provider';

CREATE INDEX IF NOT EXISTS idx_passkeys_user_id ON passkeys(user_id);
COMMENT ON INDEX idx_passkeys_user_id IS 'Supports listing a user''s passkeys and the users foreign key';

-- Area reference data (OpenSpec change globalize-venues, Decision 1). Seeded by
-- the generator scripts/areas from pinned CLDR and IANA releases; rows are
-- upserted and never deleted.

-- Countries
CREATE TABLE IF NOT EXISTS countries (
    code TEXT PRIMARY KEY,
    name_en TEXT NOT NULL,
    name_ja TEXT,
    CONSTRAINT chk_countries_code CHECK (code ~ '^[A-Z]{2}$')
);

COMMENT ON TABLE countries IS 'Countries and territories that have first-level areas, with their CLDR territory names, for the country select of the organizer console';
COMMENT ON COLUMN countries.code IS 'ISO 3166-1 alpha-2 country or territory code (e.g., KR)';
COMMENT ON COLUMN countries.name_en IS 'CLDR English territory name (e.g., South Korea)';
COMMENT ON COLUMN countries.name_ja IS 'CLDR Japanese territory name (e.g., 韓国); NULL when CLDR has none';

-- Time zones
CREATE TABLE IF NOT EXISTS time_zones (
    name TEXT PRIMARY KEY,
    name_en TEXT NOT NULL,
    name_ja TEXT
);

COMMENT ON TABLE time_zones IS 'IANA time zones a venue or ticket sale can have, with the names a screen shows for them';
COMMENT ON COLUMN time_zones.name IS 'IANA time zone name (e.g., Asia/Seoul)';
COMMENT ON COLUMN time_zones.name_en IS 'English display name, the CLDR exemplar city (e.g., Seoul) unless manual_time_zone_names.csv overrides it';
COMMENT ON COLUMN time_zones.name_ja IS 'Japanese display name (e.g., ソウル); NULL when the reference data has none';

-- Time zones of each country
CREATE TABLE IF NOT EXISTS country_time_zones (
    country_code TEXT NOT NULL,
    time_zone TEXT NOT NULL REFERENCES time_zones (name),
    PRIMARY KEY (country_code, time_zone),
    CONSTRAINT chk_country_time_zones_country_code CHECK (country_code ~ '^[A-Z]{2}$')
);

COMMENT ON TABLE country_time_zones IS 'The time zones that venues in a country can have, from the IANA zone.tab';
COMMENT ON COLUMN country_time_zones.country_code IS 'ISO 3166-1 alpha-2 country or territory code (e.g., KR)';
COMMENT ON COLUMN country_time_zones.time_zone IS 'IANA time zone name of one of the country''s zones';

-- Areas
CREATE TABLE IF NOT EXISTS areas (
    code TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    country_code TEXT NOT NULL,
    parent_code TEXT REFERENCES areas (code),
    replaced_by_code TEXT REFERENCES areas (code),
    name_en TEXT NOT NULL,
    name_ja TEXT,
    reference_latitude DOUBLE PRECISION,
    reference_longitude DOUBLE PRECISION,
    reference_point_source TEXT,
    time_zone TEXT,
    is_first_level BOOLEAN GENERATED ALWAYS AS (kind <> 'region' AND parent_code IS NULL AND replaced_by_code IS NULL) STORED,
    CONSTRAINT uq_areas_code_first_level UNIQUE (code, is_first_level),
    CONSTRAINT fk_areas_time_zone FOREIGN KEY (country_code, time_zone) REFERENCES country_time_zones (country_code, time_zone),
    CONSTRAINT chk_areas_kind CHECK (kind IN ('subdivision', 'country', 'region')),
    CONSTRAINT chk_areas_code CHECK ((kind = 'subdivision' AND code ~ '^[A-Z]{2}-[A-Z0-9]{1,3}$') OR (kind = 'country' AND code ~ '^[A-Z]{2}$') OR (kind = 'region' AND code ~ '^[A-Z]{2}-[A-Z]{4,}$')),
    CONSTRAINT chk_areas_country CHECK (left(code, 2) = country_code),
    CONSTRAINT chk_areas_reference_point CHECK ((reference_latitude IS NULL) = (reference_longitude IS NULL) AND (reference_latitude IS NULL) = (reference_point_source IS NULL)),
    CONSTRAINT chk_areas_region CHECK (kind <> 'region' OR (parent_code IS NULL AND replaced_by_code IS NULL))
);

CREATE INDEX IF NOT EXISTS idx_areas_name_en ON areas (lower(name_en));
CREATE INDEX IF NOT EXISTS idx_areas_name_ja ON areas (name_ja);

COMMENT ON TABLE areas IS 'Places named by a standard code: first-level subdivisions, countries without subdivisions, regions that group first-level areas, and lower-level or replaced codes kept only so a code can be resolved to its first-level area';
COMMENT ON COLUMN areas.code IS 'The area code: ISO 3166-2 (JP-13), ISO 3166-1 for a country without subdivisions (HK), or a region (JP-KANTO, suffix of four or more letters)';
COMMENT ON COLUMN areas.kind IS 'subdivision, country or region';
COMMENT ON COLUMN areas.country_code IS 'ISO 3166-1 alpha-2 code of the country the area belongs to; the first two letters of the code';
COMMENT ON COLUMN areas.parent_code IS 'The area that contains this one; NULL for a first-level area and for a region';
COMMENT ON COLUMN areas.replaced_by_code IS 'The area that replaced this code; NULL while the code is current';
COMMENT ON COLUMN areas.name_en IS 'English name';
COMMENT ON COLUMN areas.name_ja IS 'Japanese name; NULL when the reference data has none';
COMMENT ON COLUMN areas.reference_latitude IS 'WGS 84 latitude of the reference point proximity is measured from; NULL when the area has none';
COMMENT ON COLUMN areas.reference_longitude IS 'WGS 84 longitude of the reference point proximity is measured from; NULL when the area has none';
COMMENT ON COLUMN areas.reference_point_source IS 'Where the reference point comes from: legacy_prefecture_table, natural_earth_label, natural_earth_children or manual; NULL when the area has no reference point';
COMMENT ON COLUMN areas.time_zone IS 'The IANA time zone of the whole area; NULL when the area spans several zones or the reference data names none';
COMMENT ON COLUMN areas.is_first_level IS 'True for a current subdivision or country that has no parent: the only areas a venue or a home can name. Stored so that foreign keys can require it';
COMMENT ON INDEX idx_areas_name_en IS 'Case-insensitive lookup of an area by its English name in Area.Resolve';
COMMENT ON INDEX idx_areas_name_ja IS 'Lookup of an area by its Japanese name in Area.Resolve';

-- Region membership
CREATE TABLE IF NOT EXISTS area_memberships (
    region_code TEXT NOT NULL REFERENCES areas (code),
    member_code TEXT NOT NULL,
    member_first_level BOOLEAN NOT NULL DEFAULT TRUE CHECK (member_first_level),
    PRIMARY KEY (region_code, member_code),
    CONSTRAINT fk_area_memberships_member FOREIGN KEY (member_code, member_first_level) REFERENCES areas (code, is_first_level),
    -- chk_areas_country makes the first two letters of a code its country.
    CONSTRAINT chk_area_memberships_country CHECK (left(region_code, 2) = left(member_code, 2))
);

COMMENT ON TABLE area_memberships IS 'The first-level areas each region groups (JP-KANTO contains JP-13); a region is a grouping, not an administrative parent';
COMMENT ON COLUMN area_memberships.region_code IS 'The region';
COMMENT ON COLUMN area_memberships.member_code IS 'A first-level area the region contains';
COMMENT ON COLUMN area_memberships.member_first_level IS 'Always true; with member_code it lets the foreign key require a first-level member';

-- The home Area of each user (OpenSpec change globalize-venues, Decision 8).
CREATE TABLE IF NOT EXISTS user_home_areas (
    user_id UUID PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    area_code TEXT NOT NULL,
    area_first_level BOOLEAN NOT NULL DEFAULT TRUE CHECK (area_first_level),
    CONSTRAINT fk_user_home_areas_area FOREIGN KEY (area_code, area_first_level) REFERENCES areas (code, is_first_level)
);

COMMENT ON TABLE user_home_areas IS 'The home Area of each user: the first-level Area where the user attends live events without considering it a trip. One row per user; deleted with the user';
COMMENT ON COLUMN user_home_areas.user_id IS 'The user whose home this is';
COMMENT ON COLUMN user_home_areas.area_code IS 'Code of the first-level Area of the home (e.g., JP-13, HK)';
COMMENT ON COLUMN user_home_areas.area_first_level IS 'Always true; with area_code it lets the foreign key require a first-level Area';

-- Rollback snapshot of the one-time correction of stored venue places (OpenSpec
-- change correct-venue-places, design D6). No code reads it; drop it in a later
-- migration once the correction is verified in prod.
CREATE TABLE IF NOT EXISTS _correct_venue_places_backup (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    entity TEXT NOT NULL,
    row_data JSONB NOT NULL
);

COMMENT ON TABLE _correct_venue_places_backup IS 'Rollback snapshot of the one-time corrections of stored venues (correct-venue-places D6, keep-one-venue-per-hall decision 4): every row such a migration deleted or changed, as it was before, venues without their coordinates. No code reads it';
COMMENT ON COLUMN _correct_venue_places_backup.id IS 'Surrogate key (UUIDv7), in the order the rows were saved';
COMMENT ON COLUMN _correct_venue_places_backup.entity IS 'What the row was and what the migration did to it: the table name, followed by deleted, changed or moved';
COMMENT ON COLUMN _correct_venue_places_backup.row_data IS 'The row before the migration, as to_jsonb of the table row';

-- Venues name a first-level Area and a time zone of its country (OpenSpec
-- change globalize-venues, Decisions 1 and 5). They are added here, after
-- the reference tables they refer to.
ALTER TABLE venues ADD CONSTRAINT fk_venues_admin_area FOREIGN KEY (admin_area, admin_area_first_level) REFERENCES areas (code, is_first_level);
ALTER TABLE venues ADD CONSTRAINT fk_venues_time_zone FOREIGN KEY (country_code, time_zone) REFERENCES country_time_zones (country_code, time_zone);
ALTER TABLE ticket_sales ADD CONSTRAINT fk_ticket_sales_time_zone FOREIGN KEY (time_zone) REFERENCES time_zones (name);

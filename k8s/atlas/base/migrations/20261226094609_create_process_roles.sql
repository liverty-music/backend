-- OpenSpec change grant-each-process-only-what-it-uses, design decisions 1
-- and 2: a role without login for each backend process, holding only what its
-- code uses. Nobody is a member yet; cloud-provisioning assigns each database
-- user its role (`databaseRoles` of gcp.sql.User).
--
-- A privilege is granted by table, UPDATE by column; a row lock without an
-- update is UPDATE on the key column, the least PostgreSQL accepts. No default
-- privileges: a table added later is reachable by nobody until a migration
-- grants it. internal/testutil/dbprivilege fails when these grants and the
-- code differ in either direction, and prints the statement that repairs it.
--
-- Roles belong to the whole server, so the creation tolerates a role that
-- another database's migration created, also concurrently.
DO $$
DECLARE
  process_role TEXT;
BEGIN
  FOREACH process_role IN ARRAY ARRAY[
    'admin_console_api',
    'artist_hero_mirror',
    'artist_image_sync',
    'artist_refresh',
    'concert_discovery',
    'fan_api',
    'musicbrainz_import',
    'official_site_refresh',
    'organizer_console_api',
    'reception_api',
    'sales_phase_discovery',
    'sales_reminders',
    'venue_coordinates_refresh',
    'workflow_worker'
  ] LOOP
    BEGIN
      EXECUTE format('CREATE ROLE %I NOLOGIN', process_role);
    EXCEPTION WHEN duplicate_object OR unique_violation THEN
      NULL;
    END;
  END LOOP;
END
$$;

-- admin-console-api
GRANT USAGE ON SCHEMA app, musicbrainz TO admin_console_api;
GRANT EXECUTE ON FUNCTION app.record_announcements TO admin_console_api;
GRANT SELECT, DELETE ON app.admissions TO admin_console_api;
GRANT SELECT ON app.area_memberships TO admin_console_api;
GRANT SELECT ON app.areas TO admin_console_api;
GRANT SELECT ON app.artist_markets TO admin_console_api;
GRANT SELECT, INSERT, UPDATE (url, url_decided_by), DELETE ON app.artist_official_site TO admin_console_api;
GRANT SELECT ON app.artist_search_terms TO admin_console_api;
GRANT SELECT, INSERT, UPDATE (activity_ended, fanart, fanart_sync_time, known_names, mbid, mbid_candidates, mbid_status, name, official_site_check_time) ON app.artists TO admin_console_api;
GRANT SELECT, DELETE ON app.card_authorizations TO admin_console_api;
GRANT SELECT, UPDATE (id), DELETE ON app.checkouts TO admin_console_api;
GRANT SELECT, INSERT ON app.concert_artists TO admin_console_api;
GRANT SELECT, UPDATE (id), DELETE ON app.concert_candidates TO admin_console_api;
GRANT SELECT, INSERT ON app.concerts TO admin_console_api;
GRANT SELECT ON app.country_time_zones TO admin_console_api;
GRANT SELECT, DELETE ON app.disputes TO admin_console_api;
GRANT SELECT, INSERT, UPDATE (listed_venue_name, local_open_time, local_start_time, other_listed_venue_names), DELETE ON app.events TO admin_console_api;
GRANT SELECT ON app.followed_artists TO admin_console_api;
GRANT SELECT, UPDATE (id), DELETE ON app.lottery_entries TO admin_console_api;
GRANT SELECT ON app.order_refunds TO admin_console_api;
GRANT SELECT, UPDATE (id), DELETE ON app.orders TO admin_console_api;
GRANT SELECT, INSERT, DELETE ON app.organizer_artists TO admin_console_api;
GRANT SELECT, INSERT, UPDATE (business_address, business_phone_number, contact_email, legal_name, platform_fee_rate_bps, provider_organizer_id, representative_name, status), DELETE ON app.organizers TO admin_console_api;
GRANT SELECT ON app.payout_accounts TO admin_console_api;
GRANT INSERT ON app.rejected_concerts TO admin_console_api;
GRANT SELECT, DELETE ON app.rejected_scans TO admin_console_api;
GRANT SELECT, UPDATE (id), DELETE ON app.resale_entries TO admin_console_api;
GRANT SELECT, DELETE ON app.resale_listings TO admin_console_api;
GRANT SELECT, DELETE ON app.scanners TO admin_console_api;
GRANT SELECT, UPDATE (id), DELETE ON app.series TO admin_console_api;
GRANT SELECT ON app.series_cover_images TO admin_console_api;
GRANT SELECT, DELETE ON app.series_images TO admin_console_api;
GRANT SELECT ON app.settlement_splits TO admin_console_api;
GRANT SELECT, DELETE ON app.settlements TO admin_console_api;
GRANT SELECT, INSERT ON app.ticket_journeys TO admin_console_api;
GRANT SELECT, INSERT ON app.ticket_sale_events TO admin_console_api;
GRANT SELECT, DELETE ON app.ticket_sales TO admin_console_api;
GRANT SELECT, UPDATE (id) ON app.ticket_stocks TO admin_console_api;
GRANT SELECT, DELETE ON app.tickets TO admin_console_api;
GRANT SELECT ON app.time_zones TO admin_console_api;
GRANT SELECT ON app.user_home_areas TO admin_console_api;
GRANT SELECT ON app.users TO admin_console_api;
GRANT SELECT, INSERT, UPDATE (google_place_id) ON app.venues TO admin_console_api;
GRANT SELECT ON musicbrainz.artist_aliases TO admin_console_api;
GRANT SELECT ON musicbrainz.artist_redirects TO admin_console_api;
GRANT SELECT ON musicbrainz.artists TO admin_console_api;
GRANT SELECT ON musicbrainz.dump_state TO admin_console_api;

-- artist-hero-mirror
GRANT USAGE ON SCHEMA app TO artist_hero_mirror;
GRANT SELECT, UPDATE (hero_fanart_image_id) ON app.artists TO artist_hero_mirror;

-- artist-image-sync
GRANT USAGE ON SCHEMA app TO artist_image_sync;
GRANT SELECT, UPDATE (fanart, fanart_sync_time) ON app.artists TO artist_image_sync;
GRANT SELECT ON app.followed_artists TO artist_image_sync;
GRANT SELECT ON app.organizer_artists TO artist_image_sync;

-- artist-refresh
GRANT USAGE ON SCHEMA app, musicbrainz TO artist_refresh;
GRANT SELECT ON app.artist_markets TO artist_refresh;
GRANT SELECT, DELETE ON app.artist_official_site TO artist_refresh;
GRANT SELECT, UPDATE (activity_ended, fanart, fanart_sync_time, known_names, mbid, mbid_candidates, mbid_status, name, official_site_check_time) ON app.artists TO artist_refresh;
GRANT SELECT ON app.organizer_artists TO artist_refresh;
GRANT SELECT ON musicbrainz.artist_aliases TO artist_refresh;
GRANT SELECT ON musicbrainz.artist_redirects TO artist_refresh;
GRANT SELECT ON musicbrainz.artists TO artist_refresh;
GRANT SELECT ON musicbrainz.dump_state TO artist_refresh;

-- concert-discovery
GRANT USAGE ON SCHEMA app TO concert_discovery;
GRANT SELECT ON app.artist_official_site TO concert_discovery;
GRANT SELECT ON app.artists TO concert_discovery;
GRANT SELECT, INSERT, UPDATE (search_time, status) ON app.concert_searches TO concert_discovery;
GRANT SELECT ON app.followed_artists TO concert_discovery;
GRANT SELECT ON app.organizer_artists TO concert_discovery;
GRANT SELECT ON app.organizers TO concert_discovery;

-- fan-api
GRANT USAGE ON SCHEMA app, musicbrainz TO fan_api;
GRANT EXECUTE ON FUNCTION app.record_announcements TO fan_api;
GRANT SELECT ON app.area_memberships TO fan_api;
GRANT SELECT ON app.areas TO fan_api;
GRANT SELECT ON app.artist_markets TO fan_api;
GRANT SELECT, INSERT ON app.artist_official_site TO fan_api;
GRANT SELECT ON app.artist_search_terms TO fan_api;
GRANT SELECT, INSERT, UPDATE (id) ON app.artists TO fan_api;
GRANT SELECT, INSERT, UPDATE (provider_card_authorization_id) ON app.card_authorizations TO fan_api;
GRANT SELECT, INSERT, UPDATE (status) ON app.checkouts TO fan_api;
GRANT SELECT ON app.concert_artists TO fan_api;
GRANT SELECT ON app.country_time_zones TO fan_api;
GRANT SELECT ON app.deleted_user_identities TO fan_api;
GRANT SELECT ON app.disputes TO fan_api;
GRANT SELECT ON app.events TO fan_api;
GRANT SELECT, INSERT, DELETE ON app.follow_creations TO fan_api;
GRANT SELECT, INSERT, UPDATE (kept_artist_ids, next_tier, period_end_time, provider_customer_id, provider_subscription_id, status, tier) ON app.follow_plans TO fan_api;
GRANT SELECT, INSERT, UPDATE (hype, hype_set_by), DELETE ON app.followed_artists TO fan_api;
GRANT SELECT, INSERT, UPDATE (status) ON app.identity_verifications TO fan_api;
GRANT SELECT ON app.lottery_entries TO fan_api;
GRANT SELECT, UPDATE (read_time) ON app.notifications TO fan_api;
GRANT SELECT ON app.order_refunds TO fan_api;
GRANT SELECT, INSERT, UPDATE (card_authorization_id, status) ON app.orders TO fan_api;
GRANT SELECT ON app.organizer_artists TO fan_api;
GRANT SELECT ON app.organizers TO fan_api;
GRANT SELECT ON app.passkeys TO fan_api;
GRANT SELECT, INSERT ON app.processed_webhook_events TO fan_api;
GRANT SELECT, INSERT, UPDATE (auth, p256dh, user_id), DELETE ON app.push_subscriptions TO fan_api;
GRANT SELECT, UPDATE (state, withdraw_time) ON app.resale_entries TO fan_api;
GRANT SELECT, INSERT, UPDATE (status, withdraw_time) ON app.resale_listings TO fan_api;
GRANT SELECT ON app.seat_types TO fan_api;
GRANT SELECT ON app.series TO fan_api;
GRANT SELECT ON app.series_cover_images TO fan_api;
GRANT SELECT ON app.series_images TO fan_api;
GRANT SELECT, INSERT, UPDATE (status, status_set_by), DELETE ON app.ticket_journeys TO fan_api;
GRANT SELECT ON app.ticket_sale_events TO fan_api;
GRANT SELECT ON app.ticket_sales TO fan_api;
GRANT SELECT, UPDATE (id) ON app.ticket_stocks TO fan_api;
GRANT SELECT, UPDATE (id) ON app.tickets TO fan_api;
GRANT SELECT ON app.time_zones TO fan_api;
GRANT SELECT, INSERT, UPDATE (area_code) ON app.user_home_areas TO fan_api;
GRANT SELECT, INSERT, UPDATE (full_name, last_login_time, phone_number, preferred_language) ON app.users TO fan_api;
GRANT SELECT ON app.venues TO fan_api;
GRANT SELECT, INSERT, UPDATE (public_key, register_time) ON app.wallet_public_keys TO fan_api;
GRANT SELECT ON musicbrainz.artist_aliases TO fan_api;
GRANT SELECT ON musicbrainz.artist_homepage_links TO fan_api;
GRANT SELECT ON musicbrainz.artist_redirects TO fan_api;
GRANT SELECT ON musicbrainz.artists TO fan_api;
GRANT SELECT ON musicbrainz.dump_state TO fan_api;

-- musicbrainz-import
GRANT USAGE ON SCHEMA app, musicbrainz TO musicbrainz_import;
GRANT SELECT, INSERT, DELETE ON app.artist_markets TO musicbrainz_import;
GRANT SELECT, INSERT, DELETE ON app.artist_search_terms TO musicbrainz_import;
GRANT SELECT, INSERT, DELETE ON musicbrainz.artist_aliases TO musicbrainz_import;
GRANT SELECT, INSERT, DELETE ON musicbrainz.artist_homepage_links TO musicbrainz_import;
GRANT SELECT, INSERT, DELETE ON musicbrainz.artist_redirects TO musicbrainz_import;
GRANT SELECT, INSERT, DELETE ON musicbrainz.artists TO musicbrainz_import;
GRANT SELECT, INSERT, UPDATE (artist_count, dump_id, markets) ON musicbrainz.dump_state TO musicbrainz_import;

-- official-site-refresh
GRANT USAGE ON SCHEMA app, musicbrainz TO official_site_refresh;
GRANT SELECT, INSERT, UPDATE (url, url_decided_by) ON app.artist_official_site TO official_site_refresh;
GRANT SELECT, UPDATE (official_site_check_time) ON app.artists TO official_site_refresh;
GRANT SELECT ON app.followed_artists TO official_site_refresh;
GRANT SELECT ON app.organizer_artists TO official_site_refresh;
GRANT SELECT ON musicbrainz.artist_homepage_links TO official_site_refresh;
GRANT SELECT ON musicbrainz.artist_redirects TO official_site_refresh;
GRANT SELECT ON musicbrainz.artists TO official_site_refresh;
GRANT SELECT ON musicbrainz.dump_state TO official_site_refresh;

-- organizer-console-api
GRANT USAGE ON SCHEMA app TO organizer_console_api;
GRANT EXECUTE ON FUNCTION app.delete_ticket_stock TO organizer_console_api;
GRANT EXECUTE ON FUNCTION app.record_announcements TO organizer_console_api;
GRANT SELECT ON app.area_memberships TO organizer_console_api;
GRANT SELECT ON app.areas TO organizer_console_api;
GRANT SELECT ON app.artists TO organizer_console_api;
GRANT SELECT ON app.checkouts TO organizer_console_api;
GRANT SELECT, INSERT, DELETE ON app.concert_artists TO organizer_console_api;
GRANT SELECT, DELETE ON app.concert_candidates TO organizer_console_api;
GRANT INSERT ON app.concerts TO organizer_console_api;
GRANT SELECT ON app.countries TO organizer_console_api;
GRANT SELECT ON app.country_time_zones TO organizer_console_api;
GRANT SELECT, INSERT, UPDATE (listed_venue_name, local_event_date, local_open_time, local_start_time, per_account_limit, publish_state, series_id, venue_id), DELETE ON app.events TO organizer_console_api;
GRANT SELECT ON app.lottery_entries TO organizer_console_api;
GRANT SELECT ON app.orders TO organizer_console_api;
GRANT SELECT ON app.organizer_artists TO organizer_console_api;
GRANT SELECT ON app.organizers TO organizer_console_api;
GRANT SELECT, INSERT, UPDATE (provider_account_id, status, status_sync_time) ON app.payout_accounts TO organizer_console_api;
GRANT SELECT, INSERT, UPDATE (link_token, revoke_time, status) ON app.scanners TO organizer_console_api;
GRANT SELECT, INSERT, DELETE ON app.seat_types TO organizer_console_api;
GRANT SELECT, INSERT, UPDATE (description, source_url, title, type, unlisted_token, visibility), DELETE ON app.series TO organizer_console_api;
GRANT SELECT ON app.series_cover_images TO organizer_console_api;
GRANT SELECT, INSERT ON app.series_images TO organizer_console_api;
GRANT SELECT, INSERT ON app.ticket_journeys TO organizer_console_api;
GRANT SELECT, INSERT ON app.ticket_sale_events TO organizer_console_api;
GRANT SELECT, INSERT, UPDATE (local_end_time, local_start_time, time_zone, verification_requirement) ON app.ticket_sales TO organizer_console_api;
GRANT SELECT, INSERT ON app.ticket_stocks TO organizer_console_api;
GRANT SELECT ON app.time_zones TO organizer_console_api;
GRANT SELECT, INSERT ON app.venues TO organizer_console_api;

-- reception-api
GRANT USAGE ON SCHEMA app TO reception_api;
GRANT EXECUTE ON FUNCTION app.record_announcements TO reception_api;
GRANT SELECT, INSERT ON app.admissions TO reception_api;
GRANT SELECT ON app.events TO reception_api;
GRANT INSERT ON app.rejected_scans TO reception_api;
GRANT SELECT, UPDATE (bind_time, bound_public_key, link_token, status) ON app.scanners TO reception_api;
GRANT SELECT, UPDATE (admit_time) ON app.tickets TO reception_api;
GRANT SELECT ON app.venues TO reception_api;
GRANT SELECT ON app.wallet_public_keys TO reception_api;

-- sales-phase-discovery
GRANT USAGE ON SCHEMA app TO sales_phase_discovery;
GRANT EXECUTE ON FUNCTION app.record_announcements TO sales_phase_discovery;
GRANT SELECT ON app.artist_official_site TO sales_phase_discovery;
GRANT SELECT ON app.artists TO sales_phase_discovery;
GRANT SELECT ON app.concert_artists TO sales_phase_discovery;
GRANT SELECT, UPDATE (id) ON app.events TO sales_phase_discovery;
GRANT SELECT ON app.followed_artists TO sales_phase_discovery;
GRANT SELECT ON app.organizers TO sales_phase_discovery;
GRANT SELECT, UPDATE (id) ON app.series TO sales_phase_discovery;
GRANT SELECT ON app.series_cover_images TO sales_phase_discovery;
GRANT SELECT ON app.series_images TO sales_phase_discovery;
GRANT SELECT ON app.ticket_journeys TO sales_phase_discovery;
GRANT SELECT, INSERT ON app.ticket_sale_events TO sales_phase_discovery;
GRANT SELECT, INSERT, UPDATE (search_time) ON app.ticket_sale_searches TO sales_phase_discovery;
GRANT SELECT, INSERT, UPDATE (local_end_time, local_start_time, name, result_date, series_wide, time_zone) ON app.ticket_sales TO sales_phase_discovery;
GRANT SELECT ON app.venues TO sales_phase_discovery;

-- sales-reminders
GRANT USAGE ON SCHEMA app TO sales_reminders;
GRANT SELECT ON app.areas TO sales_reminders;
GRANT SELECT ON app.events TO sales_reminders;
GRANT SELECT ON app.ticket_journeys TO sales_reminders;
GRANT SELECT ON app.ticket_sale_events TO sales_reminders;
GRANT SELECT ON app.ticket_sale_reminders TO sales_reminders;
GRANT SELECT ON app.ticket_sales TO sales_reminders;
GRANT SELECT ON app.user_home_areas TO sales_reminders;
GRANT SELECT ON app.users TO sales_reminders;
GRANT SELECT ON app.venues TO sales_reminders;

-- venue-coordinates-refresh
GRANT USAGE ON SCHEMA app TO venue_coordinates_refresh;
GRANT SELECT, UPDATE (coordinates_fetch_time, latitude, longitude) ON app.venues TO venue_coordinates_refresh;

-- workflow-worker
GRANT USAGE ON SCHEMA app, dbos, musicbrainz TO workflow_worker;
GRANT EXECUTE ON FUNCTION app.record_announcements TO workflow_worker;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA dbos TO workflow_worker;
GRANT SELECT ON app.admissions TO workflow_worker;
GRANT SELECT ON app.area_memberships TO workflow_worker;
GRANT SELECT ON app.areas TO workflow_worker;
GRANT SELECT ON app.artist_markets TO workflow_worker;
GRANT SELECT, DELETE ON app.artist_official_site TO workflow_worker;
GRANT SELECT, UPDATE (activity_ended, fanart, fanart_sync_time, known_names, mbid, mbid_candidates, mbid_status, name, official_site_check_time) ON app.artists TO workflow_worker;
GRANT SELECT, UPDATE (expire_time) ON app.card_authorizations TO workflow_worker;
GRANT SELECT, UPDATE (capture_time, commit_time, status) ON app.checkouts TO workflow_worker;
GRANT SELECT, INSERT ON app.concert_artists TO workflow_worker;
GRANT SELECT, INSERT, UPDATE (admin_area, local_open_time, local_start_time, resolved_place_id, series_id, source_url, time_zone, title) ON app.concert_candidates TO workflow_worker;
GRANT SELECT, INSERT, UPDATE (last_find_time, search_time, status) ON app.concert_searches TO workflow_worker;
GRANT SELECT, INSERT ON app.concerts TO workflow_worker;
GRANT SELECT ON app.country_time_zones TO workflow_worker;
GRANT SELECT, INSERT, UPDATE (provider_user_id), DELETE ON app.deleted_user_identities TO workflow_worker;
GRANT SELECT, INSERT, UPDATE (amount, evidence_due_time, inquiry, provider_payout_reversal_ids, reason, settle_time, status) ON app.disputes TO workflow_worker;
GRANT SELECT, INSERT ON app.emails TO workflow_worker;
GRANT SELECT, INSERT, UPDATE (local_open_time, local_start_time, other_listed_venue_names), DELETE ON app.events TO workflow_worker;
GRANT SELECT, INSERT, UPDATE (kept_artist_ids, next_tier, period_end_time, provider_customer_id, provider_subscription_id, status, tier) ON app.follow_plans TO workflow_worker;
GRANT SELECT, UPDATE (hype, hype_set_by), DELETE ON app.followed_artists TO workflow_worker;
GRANT SELECT ON app.identity_verifications TO workflow_worker;
GRANT SELECT, INSERT, UPDATE (draw_position, lost_reason, state) ON app.lottery_entries TO workflow_worker;
GRANT SELECT, INSERT ON app.notifications TO workflow_worker;
GRANT SELECT, INSERT ON app.order_refunds TO workflow_worker;
GRANT SELECT, INSERT, UPDATE (card_brand, card_last4, pay_time, provider, provider_payment_id, provider_payment_method_id, status) ON app.orders TO workflow_worker;
GRANT SELECT ON app.organizer_artists TO workflow_worker;
GRANT SELECT ON app.organizers TO workflow_worker;
GRANT SELECT, INSERT, DELETE ON app.passkeys TO workflow_worker;
GRANT SELECT ON app.payout_accounts TO workflow_worker;
GRANT SELECT, DELETE ON app.push_subscriptions TO workflow_worker;
GRANT SELECT ON app.rejected_concerts TO workflow_worker;
GRANT SELECT, INSERT, UPDATE (draw_time, lost_reason, state) ON app.resale_entries TO workflow_worker;
GRANT SELECT, UPDATE (provider_refund_id, refund_time, resale_entry_id, sell_time, status) ON app.resale_listings TO workflow_worker;
GRANT SELECT ON app.scanners TO workflow_worker;
GRANT SELECT ON app.seat_types TO workflow_worker;
GRANT SELECT, INSERT, UPDATE (id), DELETE ON app.series TO workflow_worker;
GRANT SELECT, INSERT, DELETE ON app.series_cover_images TO workflow_worker;
GRANT SELECT, DELETE ON app.series_images TO workflow_worker;
GRANT SELECT, INSERT, UPDATE (amount, provider_payout_id, provider_payout_reversal_id) ON app.settlement_splits TO workflow_worker;
GRANT SELECT, INSERT, UPDATE (provider_charge_id, release_claim, release_time, status) ON app.settlements TO workflow_worker;
GRANT SELECT, INSERT, UPDATE (status, status_set_by) ON app.ticket_journeys TO workflow_worker;
GRANT SELECT, INSERT ON app.ticket_sale_events TO workflow_worker;
GRANT SELECT, INSERT ON app.ticket_sale_reminders TO workflow_worker;
GRANT SELECT, INSERT, UPDATE (search_time) ON app.ticket_sale_searches TO workflow_worker;
GRANT SELECT, INSERT, UPDATE (local_end_time, local_start_time, name, result_date, series_wide, time_zone) ON app.ticket_sales TO workflow_worker;
GRANT SELECT, UPDATE (id) ON app.ticket_stocks TO workflow_worker;
GRANT SELECT, INSERT, UPDATE (status) ON app.tickets TO workflow_worker;
GRANT SELECT ON app.time_zones TO workflow_worker;
GRANT SELECT ON app.user_home_areas TO workflow_worker;
GRANT SELECT, UPDATE (id), DELETE ON app.users TO workflow_worker;
GRANT SELECT, INSERT, UPDATE (google_place_id) ON app.venues TO workflow_worker;
GRANT SELECT ON musicbrainz.artist_aliases TO workflow_worker;
GRANT SELECT ON musicbrainz.artist_redirects TO workflow_worker;
GRANT SELECT ON musicbrainz.artists TO workflow_worker;
GRANT SELECT ON musicbrainz.dump_state TO workflow_worker;

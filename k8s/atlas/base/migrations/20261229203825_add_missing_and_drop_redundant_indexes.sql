-- Indexes for the lookups by payment, ticket, series and event that had none,
-- and five indexes dropped because a unique constraint or a primary key with
-- the same leading column already serves their lookups. Production held no two
-- orders with one payment (2026-12-30: no orders), so the unique index can be
-- built.
--
-- In one transaction rather than concurrently: a concurrent build that fails
-- leaves an INVALID index, and every retry then fails until someone drops it.
-- The largest of these tables has a few hundred rows, so each lock is held for
-- milliseconds; lock_timeout bounds the wait for it.
SET LOCAL lock_timeout = '5s';

-- Create index "idx_admissions_event_id" to table: "admissions"
CREATE INDEX "idx_admissions_event_id" ON "admissions" ("event_id");
-- Set comment to index: "idx_admissions_event_id" on table: "admissions"
COMMENT ON INDEX "idx_admissions_event_id" IS 'Supports the events foreign key and the blocker check and deletes of an event removal';
-- Drop index "idx_artist_official_site_artist_id" from table: "artist_official_site"
DROP INDEX "idx_artist_official_site_artist_id";
-- Create index "idx_concert_candidates_series_id" to table: "concert_candidates"
CREATE INDEX "idx_concert_candidates_series_id" ON "concert_candidates" ("series_id");
-- Set comment to index: "idx_concert_candidates_series_id" on table: "concert_candidates"
COMMENT ON INDEX "idx_concert_candidates_series_id" IS 'Optimizes reading and deleting a series'' candidates and the foreign key check of a series delete';
-- Drop index "idx_followed_artists_user_id" from table: "followed_artists"
DROP INDEX "idx_followed_artists_user_id";
-- Create index "uq_orders_provider_payment_id" to table: "orders"
CREATE UNIQUE INDEX "uq_orders_provider_payment_id" ON "orders" ("provider_payment_id") WHERE (provider_payment_id IS NOT NULL);
-- Set comment to index: "uq_orders_provider_payment_id" on table: "orders"
COMMENT ON INDEX "uq_orders_provider_payment_id" IS 'At most one order per captured payment; the lookup of the order a dispute is about';
-- Drop index "idx_organizer_artists_organizer_id" from table: "organizer_artists"
DROP INDEX "idx_organizer_artists_organizer_id";
-- Create index "idx_resale_listings_ticket_id" to table: "resale_listings"
CREATE INDEX "idx_resale_listings_ticket_id" ON "resale_listings" ("ticket_id");
-- Set comment to index: "idx_resale_listings_ticket_id" on table: "resale_listings"
COMMENT ON INDEX "idx_resale_listings_ticket_id" IS 'Optimizes finding a ticket''s listings in any status and the foreign key check of a ticket delete';
-- Create index "idx_settlements_event_id" to table: "settlements"
CREATE INDEX "idx_settlements_event_id" ON "settlements" ("event_id");
-- Set comment to index: "idx_settlements_event_id" on table: "settlements"
COMMENT ON INDEX "idx_settlements_event_id" IS 'Optimizes the blocker check and the deletes of an event removal';
-- Drop index "idx_ticket_sale_reminders_user_id" from table: "ticket_sale_reminders"
DROP INDEX "idx_ticket_sale_reminders_user_id";
-- Drop index "idx_users_provider_user_id" from table: "users"
DROP INDEX "idx_users_provider_user_id";

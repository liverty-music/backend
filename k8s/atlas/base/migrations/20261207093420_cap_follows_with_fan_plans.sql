-- Modify "followed_artists" table
ALTER TABLE "followed_artists" ADD COLUMN "create_time" timestamptz NOT NULL DEFAULT now();
-- Set comment to column: "create_time" on table: "followed_artists"
COMMENT ON COLUMN "followed_artists"."create_time" IS 'When the user followed the artist; orders follows of the same hype level when a lower follow limit removes some (follows that existed before the column have the time of its migration)';
-- Create "follow_creations" table
CREATE TABLE "follow_creations" (
  "user_id" uuid NOT NULL,
  "create_time" timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT "follow_creations_user_id_fkey" FOREIGN KEY ("user_id") REFERENCES "users" ("id") ON UPDATE NO ACTION ON DELETE CASCADE
);
-- Create index "idx_follow_creations_user_id_create_time" to table: "follow_creations"
CREATE INDEX "idx_follow_creations_user_id_create_time" ON "follow_creations" ("user_id", "create_time");
-- Set comment to table: "follow_creations"
COMMENT ON TABLE "follow_creations" IS 'One row per follow a user stored, kept when the follow is removed, so following and unfollowing the same artists still counts toward the daily cap of 50 new follows; rows older than 2 days are deleted by the next follow';
-- Set comment to column: "user_id" on table: "follow_creations"
COMMENT ON COLUMN "follow_creations"."user_id" IS 'The user who followed an artist';
-- Set comment to column: "create_time" on table: "follow_creations"
COMMENT ON COLUMN "follow_creations"."create_time" IS 'When the follow was stored';
-- Set comment to index: "idx_follow_creations_user_id_create_time" on table: "follow_creations"
COMMENT ON INDEX "idx_follow_creations_user_id_create_time" IS 'Counts a user''s new follows since the start of the day and prunes the old ones';
-- Create "follow_plans" table
CREATE TABLE "follow_plans" (
  "user_id" uuid NOT NULL,
  "tier" text NOT NULL,
  "status" text NOT NULL,
  "next_tier" text NULL,
  "period_end_time" timestamptz NULL,
  "provider_customer_id" text NULL,
  "provider_subscription_id" text NULL,
  "kept_artist_ids" uuid[] NOT NULL DEFAULT '{}',
  PRIMARY KEY ("user_id"),
  CONSTRAINT "uq_follow_plans_provider_subscription_id" UNIQUE ("provider_subscription_id"),
  CONSTRAINT "follow_plans_user_id_fkey" FOREIGN KEY ("user_id") REFERENCES "users" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "chk_follow_plans_kept_artist_ids" CHECK (cardinality(kept_artist_ids) <= 100),
  CONSTRAINT "chk_follow_plans_next_tier" CHECK (next_tier = ANY (ARRAY['live_house'::text, 'hall'::text])),
  CONSTRAINT "chk_follow_plans_provider_customer_id" CHECK ((char_length(provider_customer_id) >= 1) AND (char_length(provider_customer_id) <= 255)),
  CONSTRAINT "chk_follow_plans_provider_subscription_id" CHECK ((char_length(provider_subscription_id) >= 1) AND (char_length(provider_subscription_id) <= 255)),
  CONSTRAINT "chk_follow_plans_status" CHECK (status = ANY (ARRAY['active'::text, 'payment_failed'::text])),
  CONSTRAINT "chk_follow_plans_tier" CHECK (tier = ANY (ARRAY['live_house'::text, 'hall'::text, 'arena'::text]))
);
-- Set comment to table: "follow_plans"
COMMENT ON TABLE "follow_plans" IS 'The follow plan a user holds, mirroring the payment provider''s subscription; a user with no row is on live_house';
-- Set comment to column: "user_id" on table: "follow_plans"
COMMENT ON COLUMN "follow_plans"."user_id" IS 'The user who holds the plan';
-- Set comment to column: "tier" on table: "follow_plans"
COMMENT ON COLUMN "follow_plans"."tier" IS 'The plan in effect now: live_house (30 artists, free), hall (50, 300 JPY a month) or arena (100, 700 JPY a month)';
-- Set comment to column: "status" on table: "follow_plans"
COMMENT ON COLUMN "follow_plans"."status" IS 'active, or payment_failed while the payment provider retries a failed renewal';
-- Set comment to column: "next_tier" on table: "follow_plans"
COMMENT ON COLUMN "follow_plans"."next_tier" IS 'The smaller tier the plan moves to when the current period ends; NULL when no change is scheduled';
-- Set comment to column: "period_end_time" on table: "follow_plans"
COMMENT ON COLUMN "follow_plans"."period_end_time" IS 'When the current paid period ends; NULL at live_house';
-- Set comment to column: "provider_customer_id" on table: "follow_plans"
COMMENT ON COLUMN "follow_plans"."provider_customer_id" IS 'The payment provider''s customer record of the user, kept after a plan ends so a later payment reuses it';
-- Set comment to column: "provider_subscription_id" on table: "follow_plans"
COMMENT ON COLUMN "follow_plans"."provider_subscription_id" IS 'The payment provider''s subscription of the paid tier; NULL at live_house';
-- Set comment to column: "kept_artist_ids" on table: "follow_plans"
COMMENT ON COLUMN "follow_plans"."kept_artist_ids" IS 'Artists the user chose to keep when the follow limit drops; cleared when the limit drops';

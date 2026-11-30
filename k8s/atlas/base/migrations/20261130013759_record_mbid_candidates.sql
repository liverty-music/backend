-- Modify "artists" table
ALTER TABLE "artists" ADD COLUMN "mbid_candidates" jsonb NULL;
-- Set comment to column: "mbid_candidates" on table: "artists"
COMMENT ON COLUMN "artists"."mbid_candidates" IS 'The music catalog''s artists the MBID check compared when it marked the artist ambiguous, as a JSON array in the order the admin console lists them (the artist''s own MBID first), each with its name, country, life span, disambiguation and official site as read at that time. NULL unless mbid_status is ambiguous; written with the status and cleared when the MBID is verified.';

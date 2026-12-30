-- A User gets a display name of their own choosing (OpenSpec change
-- separate-display-name-from-legal-name, design decision 4, step 1). "name"
-- is no longer written: its default lets the previous release, which still
-- writes it, and this one run side by side. A later migration drops it.
SET LOCAL lock_timeout = '5s';
-- Modify "users" table
ALTER TABLE "users" ADD CONSTRAINT "chk_users_display_name_len" CHECK ((display_name IS NULL) OR ((char_length(display_name) >= 1) AND (char_length(display_name) <= 20))), ALTER COLUMN "name" SET DEFAULT '', ADD COLUMN "display_name" text NULL;
-- Set comment to column: "name" on table: "users"
COMMENT ON COLUMN "users"."name" IS 'No longer read or written; dropped by a later migration';
-- Set comment to column: "display_name" on table: "users"
COMMENT ON COLUMN "users"."display_name" IS 'The public name the user chose, shown on the images they share (1-20 characters); NULL while the user has none';
-- The fan API sets and removes the display name (SetDisplayName). It already
-- holds SELECT and INSERT on the table.
GRANT UPDATE (display_name) ON app.users TO fan_api;

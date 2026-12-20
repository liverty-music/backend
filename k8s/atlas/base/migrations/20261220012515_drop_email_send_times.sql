-- Modify "lottery_entries" table
ALTER TABLE "lottery_entries" DROP COLUMN "loss_email_send_time";
-- Modify "orders" table
ALTER TABLE "orders" DROP COLUMN "confirmation_send_time";
-- Modify "resale_entries" table
ALTER TABLE "resale_entries" DROP CONSTRAINT "chk_resale_entries_ended_email", DROP COLUMN "ended_email_send_time";
-- Modify "resale_listings" table
ALTER TABLE "resale_listings" DROP CONSTRAINT "chk_resale_listings_sold_email_when_sold", DROP COLUMN "sold_email_send_time";

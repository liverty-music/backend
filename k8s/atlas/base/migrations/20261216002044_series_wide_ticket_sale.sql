-- Set comment to table: "ticket_sale_events"
COMMENT ON TABLE "ticket_sale_events" IS 'The events a ticket sale is for, each an event of the sale''s Series (checked by the application): the events an Organizer''s sale sells, at least one per Organizer''s sale, and the events a discovered sale''s pages say it is for. A series-wide discovered sale names none; a discovered sale that names none and is not series-wide is for no event.';
-- Modify "ticket_sales" table
ALTER TABLE "ticket_sales" ADD CONSTRAINT "chk_ticket_sales_series_wide" CHECK ((NOT series_wide) OR (find_time IS NOT NULL)), ADD COLUMN "series_wide" boolean NOT NULL DEFAULT false;
-- Every discovered sale that names no event was read as a sale for every event of its Series; it now says so.
UPDATE "ticket_sales" ts SET "series_wide" = true
WHERE ts."find_time" IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM "ticket_sale_events" tse WHERE tse."ticket_sale_id" = ts."id");
-- Set comment to table: "ticket_sales"
COMMENT ON TABLE "ticket_sales" IS 'One sale opportunity (受付) over the events of one Series: a name, an allocation method and a window. An Organizer''s sale (find_time NULL) also has a verification requirement and names its events in ticket_sale_events; it sells every ticket stock of those events. A discovered sale (find_time set) belongs to a Series without an Organizer, either names the events its pages say it is for or is series-wide (series_wide), a sale for every event of its Series, and is only reported to fans. A closed Organizer''s lottery is drawn once none of its lottery entries is Entered.';
-- Set comment to column: "series_wide" on table: "ticket_sales"
COMMENT ON COLUMN "ticket_sales"."series_wide" IS 'True when the sale is for every event of its Series, one added later too: a discovered sale whose pages do not say which events it is for. Such a sale names no event in ticket_sale_events, and a sale that names events is never series-wide. Always false on an Organizer''s sale. Never changed by deleting or merging an event: a discovered sale that names no event and is not series-wide is for no event.';

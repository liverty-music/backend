-- Modify "rejected_scans" table
ALTER TABLE "rejected_scans" DROP CONSTRAINT "chk_rejected_scans_reason", ADD CONSTRAINT "chk_rejected_scans_reason" CHECK (reason = ANY (ARRAY[1, 2, 3, 5, 6, 7]));
-- Set comment to table: "rejected_scans"
COMMENT ON TABLE "rejected_scans" IS 'Append-only note of a refused scan (Forged, Expired, OtherEvent) or of one refused ticket in it (Voided, AlreadyAdmitted, BeingSold). Reason 1=Forged, 2=Expired, 3=OtherEvent, 5=Voided, 6=AlreadyAdmitted, 7=BeingSold (4 is retired).';
-- Set comment to column: "reason" on table: "rejected_scans"
COMMENT ON COLUMN "rejected_scans"."reason" IS 'Why it was refused: 1=Forged, 2=Expired, 3=OtherEvent, 5=Voided, 6=AlreadyAdmitted, 7=BeingSold (the ticket''s listing is being sold to another fan)';
-- Set comment to table: "resale_listings"
COMMENT ON TABLE "resale_listings" IS 'A fan''s offer of one ticket for official resale (公式リセール) at face value. Status 1=Listed, 2=Sold, 3=Withdrawn, 4=Cancelled. A Listed listing allocated to a Won resale entry is being sold: its ticket admits no one. Expired is derived when read (Listed at or after 4 hours before the event start and not being sold) and never stored. The resale fee (10% of price, rounded down) and the refund amount (price minus fee) are derived from price.';
-- The reads by which Ticket.Admit, run by reception-api, refuses a ticket whose
-- listing is being sold: whether a Listed listing of the ticket is allocated to
-- a Won resale entry. A role holds SELECT by table
-- (internal/testutil/dbprivilege).
GRANT SELECT ON app.resale_entries TO reception_api;
GRANT SELECT ON app.resale_listings TO reception_api;
-- The database user reception-api connects as is not yet a member of the role,
-- so it is granted the columns those reads use. Skipped where it does not
-- exist.
DO $$
DECLARE
  iam_role TEXT;
BEGIN
  FOR iam_role IN
    SELECT rolname FROM pg_roles WHERE rolname LIKE 'reception-api@%.iam'
  LOOP
    EXECUTE format('GRANT SELECT (id, state) ON resale_entries TO %I', iam_role);
    EXECUTE format('GRANT SELECT (ticket_id, status, resale_entry_id) ON resale_listings TO %I', iam_role);
  END LOOP;
END
$$;

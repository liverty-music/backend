-- Set comment to table: "concert_candidates"
COMMENT ON TABLE "concert_candidates" IS 'Approval queue for AI-discovered concerts. Holds only pending rows; approve publishes and deletes, reject logs and deletes. Discovery leaves out concerts already published, pending here, or held as the same listing in rejected_concerts.';

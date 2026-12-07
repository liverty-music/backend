-- Set comment to table: "watermill_events_outbox"
COMMENT ON TABLE "watermill_events_outbox" IS 'Announcements not yet delivered to NATS JetStream; a row is deleted when JetStream acknowledges it. Written by entity behaviors in their own transaction, read by the forwarder in workflow-worker.';

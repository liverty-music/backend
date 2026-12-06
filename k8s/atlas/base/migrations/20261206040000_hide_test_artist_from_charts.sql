-- Liverty Music Band, the test Artist of the production E2E checks (the
-- Organizer e2e-test; frontend docs/prod-e2e-fixtures.md), appeared in fans'
-- Discovery: its published public Events count as upcoming concerts, and
-- migration 20261128081810 made it Verified. Marking its activity ended leaves
-- it out of charts, name search and similar artists, and the concert and
-- ticket-sale searches skip it; its Events, follows and the E2E checks do not
-- read the flag. Nothing refreshes it back: its MBID is unknown to the music
-- catalog, which Refresh answers by changing nothing.
SET search_path TO app, public;

UPDATE artists SET activity_ended = true WHERE id = '01a16d79-1fe5-7825-9fb0-dd6818f202f0';

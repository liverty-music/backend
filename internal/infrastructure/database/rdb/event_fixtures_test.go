package rdb_test

import (
	"context"
	"testing"

	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/stretchr/testify/require"
)

// eventIdentityDDL is the constraint that replaces the events' unique index
// (OpenSpec change keep-one-event-per-concert, design decision 2). The
// migration that adds it runs after the release that needs it, so until then
// the tests that depend on the identity rule add it themselves.
const eventIdentityDDL = `
	DO $$
	BEGIN
		IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'ex_events_identity') THEN
			ALTER TABLE events ADD CONSTRAINT ex_events_identity EXCLUDE USING gist (
				venue_id WITH =,
				local_event_date WITH =,
				(CASE WHEN COALESCE(draft_local_start_time, local_start_time) IS NULL
					THEN int4range(NULL, NULL)
					ELSE int4range(
						EXTRACT(EPOCH FROM COALESCE(draft_local_start_time, local_start_time))::int,
						EXTRACT(EPOCH FROM COALESCE(draft_local_start_time, local_start_time))::int + 1)
				END) WITH &&
			) DEFERRABLE INITIALLY IMMEDIATE;
			DROP INDEX uq_events_natural_key;
		END IF;
	END
	$$
`

// applyEventIdentityConstraint gives the database the identity constraint.
func applyEventIdentityConstraint(t *testing.T, db *rdb.Database) {
	t.Helper()
	_, err := db.Pool.Exec(context.Background(), eventIdentityDDL)
	require.NoError(t, err)
}

// turnIntoDraft makes a stored event of a first-party series an event only its
// Organizer knows: its details become its EventDraft.
func turnIntoDraft(t *testing.T, db *rdb.Database, eventID string) {
	t.Helper()
	ctx := context.Background()
	_, err := db.Pool.Exec(ctx, `
		INSERT INTO event_draft_artists (event_id, artist_id)
		SELECT event_id, artist_id FROM concert_artists WHERE event_id = $1
	`, eventID)
	require.NoError(t, err)
	_, err = db.Pool.Exec(ctx, `DELETE FROM concert_artists WHERE event_id = $1`, eventID)
	require.NoError(t, err)
	_, err = db.Pool.Exec(ctx, `
		UPDATE events SET
			draft_series_id = series_id,
			draft_listed_venue_name = COALESCE(listed_venue_name, 'Fixture Hall'),
			draft_local_start_time = local_start_time,
			draft_local_open_time = local_open_time,
			draft_per_account_limit = COALESCE(per_account_limit, 4),
			series_id = NULL, listed_venue_name = NULL, local_start_time = NULL,
			local_open_time = NULL, per_account_limit = NULL, publish_state = NULL
		WHERE id = $1
	`, eventID)
	require.NoError(t, err)
}

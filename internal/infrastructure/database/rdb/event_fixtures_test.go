package rdb_test

import (
	"context"
	"testing"

	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/stretchr/testify/require"
)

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

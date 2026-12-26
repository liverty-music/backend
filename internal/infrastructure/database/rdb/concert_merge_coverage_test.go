package rdb_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMerge_ForeignKeyCatalog holds Concert.Merge to every table that refers
// to an event: it moves the source's rows to the target, or the table only
// ever holds rows of a PUBLISHED or CANCELLED event, which is never a source.
// A table added later fails this test until Merge handles it.
func TestMerge_ForeignKeyCatalog(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	const (
		moved         = "moved to the target"
		neverOnSource = "only for a PUBLISHED or CANCELLED event, which is never merged away"
	)
	handled := map[string]string{
		"concerts":            moved,
		"concert_artists":     moved,
		"event_draft_artists": moved,
		"ticket_journeys":     moved,
		"ticket_sale_events":  moved,
		"ticket_stocks":       moved,
		"scanners":            moved,
		"tickets":             neverOnSource,
		"settlements":         neverOnSource,
		"admissions":          neverOnSource,
		"rejected_scans":      neverOnSource,
	}

	rows, err := db.Pool.Query(context.Background(), `
		SELECT DISTINCT c.conrelid::regclass::text
		FROM pg_constraint c
		WHERE c.contype = 'f' AND c.confrelid IN ('app.events'::regclass, 'app.concerts'::regclass)
	`)
	require.NoError(t, err)
	referencing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)

	want := make([]string, 0, len(handled))
	for table := range handled {
		want = append(want, table)
	}
	assert.ElementsMatch(t, want, referencing)
}

package rdb_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/messaging"
)

// testAnnouncer records announcements as deliver-announcement workflows of the
// test database, as the repositories do in production. No worker runs them.
var testAnnouncer = messaging.NewAnnouncer(pb.NewAnnouncementEncoder())

// failingAnnouncer fails every recording, standing for an announcement that
// cannot be recorded inside the operation's transaction.
type failingAnnouncer struct{}

func (failingAnnouncer) Record(context.Context, pgx.Tx, string, messaging.Announcement) error {
	return errors.New("announcement not recorded")
}

func (failingAnnouncer) RecordAll(context.Context, pgx.Tx, string, []messaging.Announcement) error {
	return errors.New("announcement not recorded")
}

// recordedAnnouncementsQuery selects the inputs of the deliver-announcement
// workflows recorded after the mark $1, in the order they were recorded: the
// ids are UUIDv7.
const recordedAnnouncementsQuery = `
	SELECT inputs::jsonb->'positionalArgs'->0
	FROM dbos.workflow_input
	WHERE workflow_uuid LIKE 'deliver-announcement:%' AND workflow_uuid > $1
	  AND inputs::jsonb->'positionalArgs'->0->>'subject' = ANY($2)
	ORDER BY workflow_uuid`

// announcementMark returns the newest recorded announcement, so a test reads
// only those recorded after it; empty when there is none.
func announcementMark(t *testing.T, db *rdb.Database) string {
	t.Helper()
	var mark string
	require.NoError(t, db.Pool.QueryRow(context.Background(),
		`SELECT COALESCE(MAX(workflow_uuid), '') FROM dbos.workflow_status WHERE name = 'deliver-announcement'`).Scan(&mark))
	return mark
}

// announcementsSince returns the announcements of the subjects recorded after
// mark, as their receivers get them.
func announcementsSince(t *testing.T, db *rdb.Database, mark string, subjects ...string) []entity.Announcement {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), recordedAnnouncementsQuery, mark, subjects)
	require.NoError(t, err)
	out, err := pgx.CollectRows(rows, pgx.RowTo[entity.Announcement])
	require.NoError(t, err)
	return out
}

// countAnnouncements returns the number of recorded announcements.
func countAnnouncements(t *testing.T, db *rdb.Database) int {
	t.Helper()
	var n int
	require.NoError(t, db.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM dbos.workflow_status WHERE name = 'deliver-announcement'`).Scan(&n))
	return n
}

// announcedSince returns the announcements of subject recorded after mark
// whose payload, decoded into a new T, satisfies match; tests running at the
// same time record their own, so match picks this test's entities.
func announcedSince[T proto.Message](t *testing.T, db *rdb.Database, mark string, subject string, newT func() T, match func(T) bool) []T {
	t.Helper()
	var out []T
	for _, a := range announcementsSince(t, db, mark, subject) {
		msg := newT()
		require.NoError(t, proto.Unmarshal(a.Payload, msg))
		if match(msg) {
			out = append(out, msg)
		}
	}
	return out
}

// announcedAbout returns the announcements of subject recorded after mark that
// are about about, decoded into new Ts.
func announcedAbout[T proto.Message](t *testing.T, db *rdb.Database, mark string, subject, about string, newT func() T) []T {
	t.Helper()
	var out []T
	for _, a := range announcementsSince(t, db, mark, subject) {
		if a.About != about {
			continue
		}
		msg := newT()
		require.NoError(t, proto.Unmarshal(a.Payload, msg))
		out = append(out, msg)
	}
	return out
}

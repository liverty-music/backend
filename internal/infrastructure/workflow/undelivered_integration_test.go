package workflow_test

import (
	"context"
	"encoding/binary"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/usecase"
)

// outboxPool returns a pool on a database of the test's own with no
// announcement, so the report reads only the rows this test writes.
func outboxPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), testutil.NewDatabase(t).URL("app"))
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func TestAdmin_ReportsTheOutboxOfThePreviousRelease(t *testing.T) {
	ctx := context.Background()
	pool := outboxPool(t)
	logger, logs := newLogger(t)
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

	age, err := workflow.ReportUndelivered(ctx, logger, pool, now)
	require.NoError(t, err)
	assert.Zero(t, age, "an empty outbox reports 0")

	_, err = pool.Exec(ctx, `INSERT INTO watermill_events_outbox (uuid, payload, create_time) VALUES ('a', '{"destination_topic":"FOLLOW.created"}', $1)`, now.Add(-11*time.Minute))
	require.NoError(t, err)

	age, err = workflow.ReportUndelivered(ctx, logger, pool, now)
	require.NoError(t, err)
	assert.Greater(t, age, 600.0)
	assert.Contains(t, logs.String(), workflow.LogKeyAnnouncementUndelivered)
	assert.Contains(t, logs.String(), "FOLLOW.created")
}

// announceAt records an announcement of subject as a repository does, made age
// before now, and returns its id.
func announceAt(t *testing.T, pool *pgxpool.Pool, now time.Time, age time.Duration, subject string) string {
	t.Helper()
	at := now.Add(-age)
	id := uuid.Must(uuid.NewV7())
	binary.BigEndian.PutUint64(id[:8], uint64(at.UnixMilli())<<16|uint64(binary.BigEndian.Uint16(id[6:8])))
	_, err := pool.Exec(context.Background(),
		`SELECT app.record_announcements($1, $2, '{}', ARRAY[$3], ARRAY[''], ARRAY[''])`, subject, at, id.String())
	require.NoError(t, err)
	return id.String()
}

// setStatus moves the workflow id to status, as a worker does.
func setStatus(t *testing.T, pool *pgxpool.Pool, id, status string) {
	t.Helper()
	tag, err := pool.Exec(context.Background(), `UPDATE dbos.workflow_status SET status = $2 WHERE workflow_uuid = $1`, id, status)
	require.NoError(t, err)
	require.Equal(t, int64(1), tag.RowsAffected())
}

// setStartedAt makes the workflow id one its queue started at at.
func setStartedAt(t *testing.T, pool *pgxpool.Pool, id string, at time.Time) {
	t.Helper()
	setStatus(t, pool, id, "PENDING")
	_, err := pool.Exec(context.Background(),
		`UPDATE dbos.workflow_status SET started_at_epoch_ms = $2, rate_limited = TRUE WHERE workflow_uuid = $1`, id, at.UnixMilli())
	require.NoError(t, err)
}

// startReceiver stores the run of a receiver in status.
func startReceiver(t *testing.T, pool *pgxpool.Pool, receiver, announcementID, status string) {
	t.Helper()
	name := usecase.ReceiverWorkflowPrefix + receiver
	id := name + ":" + announcementID
	_, err := pool.Exec(context.Background(),
		`SELECT dbos.enqueue_workflow(workflow_name => $1, queue_name => 'deliveries', workflow_id => $2)`, name, id)
	require.NoError(t, err)
	setStatus(t, pool, id, status)
}

func TestAdmin_ReportsTheOldestDeliveryNotStarted(t *testing.T) {
	ctx := context.Background()
	now := time.Now().Truncate(time.Millisecond)
	const known = usecase.ReceiverWorkflowPrefix + "send-push"

	report := func(t *testing.T, pool *pgxpool.Pool) (float64, string) {
		t.Helper()
		logger, logs := newLogger(t)
		age, err := workflow.ReportUndelivered(ctx, logger, pool, now, usecase.WorkflowDeliverAnnouncement, known)
		require.NoError(t, err)
		return age, logs.String()
	}

	// @spec components/infrastructure/backend/process/event-delivery "Event unknown for 10 minutes"
	t.Run("an announcement whose event the worker does not know", func(t *testing.T) {
		pool := outboxPool(t)
		id := announceAt(t, pool, now, 11*time.Minute, "NEW.event")
		announceAt(t, pool, now, time.Minute, "FOLLOW.created")
		setStatus(t, pool, usecase.WorkflowDeliverAnnouncement+":"+id, "PENDING")

		age, logs := report(t, pool)

		assert.InDelta(t, 660, age, 1)
		assert.Contains(t, logs, workflow.LogKeyAnnouncementUndelivered)
		assert.Contains(t, logs, "NEW.event")
		assert.Contains(t, logs, now.Add(-11*time.Minute).Format("2006-01-02T15:04"), "the time it was recorded")
		assert.NotContains(t, logs, `"receiver"`)
	})

	// @spec components/infrastructure/backend/process/event-delivery "Large draw that is being delivered"
	t.Run("a long list whose queue goes on starting is not held up", func(t *testing.T) {
		pool := outboxPool(t)
		started := announceAt(t, pool, now, time.Hour, "LOTTERY_ENTRY.lost")
		announceAt(t, pool, now, time.Hour, "LOTTERY_ENTRY.lost")
		setStartedAt(t, pool, usecase.WorkflowDeliverAnnouncement+":"+started, now.Add(-time.Minute))

		age, logs := report(t, pool)
		assert.InDelta(t, 60, age, 1, "since the last start, also for the one just taken")
		assert.Empty(t, logs)

		setStartedAt(t, pool, usecase.WorkflowDeliverAnnouncement+":"+started, now.Add(-11*time.Minute))
		age, logs = report(t, pool)
		assert.InDelta(t, 660, age, 1, "the queue has stopped starting")
		assert.Contains(t, logs, "LOTTERY_ENTRY.lost")
	})

	t.Run("another queue that starts does not hide one that does not", func(t *testing.T) {
		pool := outboxPool(t)
		id := announceAt(t, pool, now, time.Hour, "FOLLOW.created")
		setStatus(t, pool, usecase.WorkflowDeliverAnnouncement+":"+id, "SUCCESS")
		startReceiver(t, pool, "send-push", id, "ENQUEUED")
		announceAt(t, pool, now, time.Minute, "FOLLOW.created")
		other := announceAt(t, pool, now, time.Minute, "FOLLOW.created")
		setStartedAt(t, pool, usecase.WorkflowDeliverAnnouncement+":"+other, now)

		age, logs := report(t, pool)
		assert.InDelta(t, 3600, age, 1)
		assert.Contains(t, logs, "send-push")
	})

	t.Run("a receiver that waits for its turn", func(t *testing.T) {
		pool := outboxPool(t)
		id := announceAt(t, pool, now, 11*time.Minute, "FOLLOW.created")
		setStatus(t, pool, usecase.WorkflowDeliverAnnouncement+":"+id, "SUCCESS")
		startReceiver(t, pool, "send-push", id, "ENQUEUED")

		age, logs := report(t, pool)

		assert.InDelta(t, 660, age, 1)
		assert.Contains(t, logs, "FOLLOW.created")
		assert.Contains(t, logs, "send-push")
	})

	t.Run("a receiver that an old worker took under a name this one does not have", func(t *testing.T) {
		pool := outboxPool(t)
		id := announceAt(t, pool, now, 11*time.Minute, "FOLLOW.created")
		setStatus(t, pool, usecase.WorkflowDeliverAnnouncement+":"+id, "SUCCESS")
		startReceiver(t, pool, "removed", id, "PENDING")

		age, logs := report(t, pool)

		assert.InDelta(t, 660, age, 1)
		assert.Contains(t, logs, "removed")
	})

	t.Run("a receiver that started, one that ended and a young announcement are not reported", func(t *testing.T) {
		pool := outboxPool(t)
		id := announceAt(t, pool, now, time.Hour, "FOLLOW.created")
		setStatus(t, pool, usecase.WorkflowDeliverAnnouncement+":"+id, "SUCCESS")
		startReceiver(t, pool, "send-push", id, "PENDING")
		startReceiver(t, pool, "removed", id, "ERROR")

		age, logs := report(t, pool)
		assert.Zero(t, age)
		assert.Empty(t, logs)

		announceAt(t, pool, now, time.Minute, "FOLLOW.created")
		age, logs = report(t, pool)
		assert.InDelta(t, 60, age, 1)
		assert.Empty(t, logs)
	})

	t.Run("the older of a delivery and an outbox row", func(t *testing.T) {
		pool := outboxPool(t)
		announceAt(t, pool, now, 11*time.Minute, "FOLLOW.created")
		_, err := pool.Exec(ctx, `INSERT INTO watermill_events_outbox (uuid, payload, create_time) VALUES ('a', '{"destination_topic":"ORDER.paid"}', $1)`, now.Add(-12*time.Minute))
		require.NoError(t, err)

		age, logs := report(t, pool)

		assert.InDelta(t, 720, age, 1)
		assert.Contains(t, logs, "ORDER.paid")
	})
}

// The report runs every 5 minutes beside 30 days of ended workflows, so what it
// reads must not grow with them: on the production database reading them all
// took 2 to 7 seconds, in which other queries waited too.
//
// @spec components/infrastructure/backend/process/durable-workflows "Report beside 30 days of ended workflows"
func TestAdmin_ReportDoesNotReadTheEndedWorkflows(t *testing.T) {
	ctx := context.Background()
	pool := outboxPool(t)
	// Half of them ended a draw's deliveries, which their queue counted.
	_, err := pool.Exec(ctx, `
		INSERT INTO dbos.workflow_status (workflow_uuid, status, name, queue_name, created_at, updated_at, started_at_epoch_ms, rate_limited)
		SELECT 'ended:' || n, 'SUCCESS', 'ended', CASE n % 2 WHEN 0 THEN 'default' ELSE 'announcements' END, n, n, n, n % 2 = 1
		FROM generate_series(1, 20000) n`)
	require.NoError(t, err)
	announceAt(t, pool, time.Now(), time.Minute, "FOLLOW.created")
	// VACUUM too, as autovacuum does after so many rows.
	_, err = pool.Exec(ctx, `VACUUM ANALYZE dbos.workflow_status`)
	require.NoError(t, err)

	var plans []struct {
		Plan struct {
			Hit  int `json:"Shared Hit Blocks"`
			Read int `json:"Shared Read Blocks"`
		}
	}
	require.NoError(t, pool.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+workflow.OldestDeliveryQuery,
		usecase.WorkflowDeliverAnnouncement, usecase.ReceiverWorkflowPrefix, []string{usecase.WorkflowDeliverAnnouncement}).Scan(&plans))

	require.Len(t, plans, 1)
	assert.Less(t, plans[0].Plan.Hit+plans[0].Plan.Read, 30, "pages read, of the several hundred the ended workflows fill")
}

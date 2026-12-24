package workflow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pannpers/go-logging/logging"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/liverty-music/backend/internal/infrastructure/messaging"
	"github.com/liverty-music/backend/internal/usecase"
)

// LogKeyWorkflowNeedsAdmin is the log message of a workflow that needs an
// admin, logged once for each such workflow the report sees, with its
// workflow_id, workflow_name and status. The runbook
// (cloud-provisioning docs/runbooks/workflow-needs-admin.md) searches for it.
const LogKeyWorkflowNeedsAdmin = "workflow needs an admin"

// LogKeyAnnouncementUndelivered is the message of the error log of an
// announcement not handed to its receivers, or of a receiver not started, held
// up for 10 minutes.
const LogKeyAnnouncementUndelivered = "announcement not delivered"

// needsAdminStatuses are the ends of a workflow nobody planned for: it ended
// with an error, its process stopped during it too often, or it passed its
// deadline or was cancelled. A workflow in one of them stays until an admin
// resumes, forks or deletes it.
var needsAdminStatuses = []dbos.WorkflowStatusType{
	dbos.WorkflowStatusError,
	dbos.WorkflowStatusMaxRecoveryAttemptsExceeded,
	dbos.WorkflowStatusCancelled,
}

const (
	// ReportScheduleName runs reportNeedsAdmin every 5 minutes, so a workflow
	// that needs an admin is reported within 5 minutes. DBOS cron expressions
	// carry a seconds field.
	ReportScheduleName = "report-workflows-needing-admin"
	reportSchedule     = "0 */5 * * * *"

	// RetentionScheduleName runs deleteOld at 03:00 Asia/Tokyo every day.
	RetentionScheduleName = "delete-old-workflows"
	retentionSchedule     = "0 0 3 * * *"
	retentionTimezone     = "Asia/Tokyo"

	// retention is how long a workflow that ended successfully is kept.
	retention = 30 * 24 * time.Hour

	needsAdminGauge = "workflow.needs_admin"

	// undeliveredAgeGauge is for how many seconds the delivery held up the
	// longest has been so, 0 when none waits to start. The alert
	// fires above 600 (10 minutes), and when the gauge is absent.
	undeliveredAgeGauge = "event_delivery.oldest_undelivered_age_seconds"

	// undeliveredReportAge is how long an announcement is held up before it is
	// logged for an admin.
	undeliveredReportAge = 10 * time.Minute
)

// gaugeKey is one series of the workflow.needs_admin gauge.
type gaugeKey struct {
	name   string
	status string
}

// admin runs the worker's two schedules: the report of workflows that need an
// admin, which feeds the workflow.needs_admin gauge, and the deletion of old
// successful workflows. Its state is the registered workflow names, the
// gauge's last values and the workflows already logged; the values and the
// logged workflows start empty when the worker does.
type admin struct {
	logger *logging.Logger
	// pool reads the deliveries (schema dbos) and the outbox of the previous
	// release (watermill_events_outbox on the search path).
	pool *pgxpool.Pool

	mu     sync.Mutex
	now    func() time.Time
	names  []string
	counts map[gaugeKey]int64
	logged map[string]bool
	// undeliveredAge is the last value of the undelivered-age gauge.
	undeliveredAge float64
	// undeliveredLogged is the last oldest undelivered announcement logged, so
	// each is logged once.
	undeliveredLogged undelivered
}

func newAdmin(logger *logging.Logger, pool *pgxpool.Pool) (*admin, error) {
	a := &admin{
		logger: logger,
		pool:   pool,
		now:    time.Now,
		counts: map[gaugeKey]int64{},
		logged: map[string]bool{},
	}
	_, err := otel.Meter(tracerName).Int64ObservableGauge(needsAdminGauge,
		metric.WithDescription("Workflows that ended in a state an admin must resolve, by workflow name and status"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			a.mu.Lock()
			defer a.mu.Unlock()
			for k, v := range a.counts {
				o.Observe(v, metric.WithAttributes(
					attribute.String("workflow_name", k.name),
					attribute.String("status", k.status),
				))
			}
			return nil
		}),
	)
	if err != nil {
		return nil, toAppErr(err, "register the "+needsAdminGauge+" gauge")
	}
	_, err = otel.Meter(tracerName).Float64ObservableGauge(undeliveredAgeGauge,
		metric.WithDescription("How long the announcement held up the longest has waited for a delivery to start"),
		metric.WithUnit("s"),
		metric.WithFloat64Callback(func(_ context.Context, o metric.Float64Observer) error {
			a.mu.Lock()
			defer a.mu.Unlock()
			o.Observe(a.undeliveredAge)
			return nil
		}),
	)
	if err != nil {
		return nil, toAppErr(err, "register the "+undeliveredAgeGauge+" gauge")
	}
	return a, nil
}

// register registers the two schedule workflows and their schedules. They
// are plain functions, not usecase workflows: DBOS schedules address a
// workflow by its plain name.
// track adds a registered workflow to the gauge, which reports 0 for it in
// every status until one of its runs needs an admin. A series at 0 shows the
// report runs and the metric arrives, which no series at all would not.
func (a *admin) track(name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.names = append(a.names, name)
}

func (a *admin) register(r *Runtime) error {
	a.track(ReportScheduleName)
	a.track(RetentionScheduleName)
	dbos.RegisterWorkflow(r.ctx, a.reportNeedsAdmin, dbos.WithWorkflowName(ReportScheduleName))
	dbos.RegisterWorkflow(r.ctx, a.deleteOld, dbos.WithWorkflowName(RetentionScheduleName))
	err := dbos.ApplySchedules(r.ctx, []dbos.ScheduleSpec{
		{ScheduleName: ReportScheduleName, Schedule: reportSchedule, WorkflowName: ReportScheduleName},
		{ScheduleName: RetentionScheduleName, Schedule: retentionSchedule, CronTimezone: retentionTimezone, WorkflowName: RetentionScheduleName},
	})
	return toAppErr(err, "apply the workflow schedules")
}

// reportNeedsAdmin counts the workflows that need an admin into the gauge,
// which stays above 0 while one exists, and logs each such workflow once.
// It then reports the oldest announcement not yet delivered (reportUndelivered).
func (a *admin) reportNeedsAdmin(ctx dbos.Context, in dbos.ScheduledWorkflowInput) (int, error) {
	n, err := a.reportWorkflows(ctx)
	if err != nil {
		return n, err
	}
	_, err = dbos.RunAsStep(ctx, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, a.reportUndelivered(ctx)
	}, dbos.WithStepName("report undelivered"))
	return n, err
}

// undelivered is one announcement not yet delivered.
type undelivered struct {
	// subject is its event; empty when the record of the announcement is gone.
	subject string
	// recordTime is when it was recorded.
	recordTime time.Time
	// heldSince is since when nothing has moved it on (see oldestDeliveryQuery).
	heldSince time.Time
	// receiver is the receiver that has not started; empty when none was started.
	receiver string
}

// oldestDeliveryQuery reads the delivery held up the longest among those that
// have not started: a deliver-announcement that has not ended, which waits for
// its turn or for a worker that knows its event, or a receiver that waits for
// its turn or that a worker took under a name this one ($3) does not have.
//
// The queues limit starts, so a draw of 20,000 entries waits for more than an
// hour while everything works. A delivery that waits for its turn is therefore
// held up only since its queue last started one, and one a worker took since it
// was taken; never since before it was recorded.
//
// Ids are <workflow name>:<announcement id>, and announcement ids are UUIDv7,
// which hold the record time; the copy an admin forks has another id and is not
// a delivery that waits. The event is in the input of the deliver-announcement,
// which PostgreSQL wrote as plain JSON.
//
// What it reads does not grow with the ended workflows, of which 30 days are
// kept. DBOS indexes the others in two partial indexes, one for ENQUEUED and
// PENDING and one for DELAYED, and PostgreSQL uses a partial index only for a
// condition that implies the index's own, so the condition on the status has the
// same two parts. The last start is looked up once for each queue in which
// something waits, at the end of the index on the starts.
const oldestDeliveryQuery = `
	WITH waiting AS MATERIALIZED (
	    SELECT name, status, queue_name, started_at_epoch_ms, right(workflow_uuid, 36) AS announcement_id,
	           uuid_extract_timestamp(right(workflow_uuid, 36)::uuid) AS record_time
	    FROM dbos.workflow_status
	    WHERE (status IN ('ENQUEUED', 'PENDING') OR status = 'DELAYED')
	      AND workflow_uuid = name || ':' || right(workflow_uuid, 36)
	      AND (name = $1
	           OR starts_with(name, $2) AND (status <> 'PENDING' OR name <> ALL($3)))
	), queues AS (
	    SELECT queue_name,
	           (SELECT max(s.started_at_epoch_ms) FROM dbos.workflow_status s
	            WHERE s.rate_limited = TRUE AND s.queue_name = d.queue_name) AS last_start
	    FROM (SELECT DISTINCT queue_name FROM waiting) d
	), held AS (
	    SELECT w.name, w.announcement_id, w.record_time,
	           GREATEST(w.record_time, to_timestamp(CASE w.status WHEN 'PENDING' THEN w.started_at_epoch_ms ELSE q.last_start END / 1000.0)) AS held_since
	    FROM waiting w
	    LEFT JOIN queues q ON q.queue_name = w.queue_name
	)
	SELECT h.name, h.record_time, h.held_since,
	       COALESCE(i.inputs::jsonb->'positionalArgs'->0->>'subject', '')
	FROM held h
	LEFT JOIN dbos.workflow_input i ON i.workflow_uuid = $1 || ':' || h.announcement_id
	ORDER BY h.held_since, h.announcement_id, h.name
	LIMIT 1`

// oldestDelivery returns the delivery held up the longest among those that have
// not started, or false when there is none. names are the workflows this worker
// runs.
func oldestDelivery(ctx context.Context, pool *pgxpool.Pool, names []string) (undelivered, bool, error) {
	var (
		name string
		u    undelivered
	)
	err := pool.QueryRow(ctx, oldestDeliveryQuery, usecase.WorkflowDeliverAnnouncement, usecase.ReceiverWorkflowPrefix, names).
		Scan(&name, &u.recordTime, &u.heldSince, &u.subject)
	if errors.Is(err, pgx.ErrNoRows) {
		return undelivered{}, false, nil
	}
	if err != nil {
		return undelivered{}, false, fmt.Errorf("read the oldest delivery not started: %w", err)
	}
	if name != usecase.WorkflowDeliverAnnouncement {
		u.receiver = strings.TrimPrefix(name, usecase.ReceiverWorkflowPrefix)
	}
	return u, true, nil
}

// reportUndelivered sets the undelivered-age gauge from the announcement held up
// the longest, as a workflow or in the outbox of the previous release,
// and logs that announcement once, with its event, its record time and the
// receiver that has not started, when it is held up for longer than undeliveredReportAge.
func (a *admin) reportUndelivered(ctx context.Context) error {
	a.mu.Lock()
	names := slices.Clone(a.names)
	a.mu.Unlock()
	oldest, ok, err := oldestDelivery(ctx, a.pool, names)
	if err != nil {
		return toAppErr(err, "read the deliveries")
	}
	row, inOutbox, err := messaging.OldestUndelivered(ctx, a.pool)
	if err != nil {
		return toAppErr(err, "read the outbox")
	}
	if inOutbox && (!ok || row.RecordTime.Before(oldest.heldSince)) {
		oldest, ok = undelivered{subject: row.Subject, recordTime: row.RecordTime, heldSince: row.RecordTime}, true
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if !ok {
		a.undeliveredAge = 0
		return nil
	}
	age := a.now().Sub(oldest.heldSince)
	a.undeliveredAge = age.Seconds()
	if age < undeliveredReportAge || oldest == a.undeliveredLogged {
		return nil
	}
	a.undeliveredLogged = oldest
	attrs := []slog.Attr{
		slog.String("subject", oldest.subject),
		slog.Time("record_time", oldest.recordTime),
		slog.Duration("held_up_for", age),
	}
	if oldest.receiver != "" {
		attrs = append(attrs, slog.String("receiver", oldest.receiver))
	}
	a.logger.Error(ctx, LogKeyAnnouncementUndelivered, nil, attrs...)
	return nil
}

// reportWorkflows is the first step of reportNeedsAdmin.
func (a *admin) reportWorkflows(ctx dbos.Context) (int, error) {
	return dbos.RunAsStep(ctx, func(ctx context.Context) (int, error) {
		statuses, err := dbos.ListWorkflows(ctx.(dbos.Context),
			dbos.WithFilterStatus(needsAdminStatuses...),
			dbos.WithFilterLoadInput(false),
			dbos.WithFilterLoadOutput(false),
		)
		if err != nil {
			return 0, toAppErr(err, "list the workflows that need an admin")
		}

		a.mu.Lock()
		defer a.mu.Unlock()
		// Every registered workflow reports 0 in every status, and a series that
		// had workflows and has none now drops back to 0, so the alert closes.
		for k := range a.counts {
			a.counts[k] = 0
		}
		for _, name := range a.names {
			for _, status := range needsAdminStatuses {
				a.counts[gaugeKey{name: name, status: string(status)}] = 0
			}
		}
		for _, s := range statuses {
			a.counts[gaugeKey{name: s.Name, status: string(s.Status)}]++
			if a.logged[s.ID] {
				continue
			}
			a.logged[s.ID] = true
			a.logger.Error(ctx, LogKeyWorkflowNeedsAdmin, s.Error,
				slog.String("workflow_id", s.ID),
				slog.String("workflow_name", s.Name),
				slog.String("status", string(s.Status)),
			)
		}
		return len(statuses), nil
	}, dbos.WithStepName("report"))
}

// deleteOld deletes the workflows that ended successfully and were created
// more than retention ago. A workflow that has not ended or needs an admin is
// kept whatever its age. The list is a step, so a resumed run deletes the same
// workflows; the delete is checkpointed by DBOS itself, which refuses it
// inside a step.
func (a *admin) deleteOld(ctx dbos.Context, _ dbos.ScheduledWorkflowInput) (int, error) {
	ids, err := dbos.RunAsStep(ctx, func(ctx context.Context) ([]string, error) {
		a.mu.Lock()
		now := a.now()
		a.mu.Unlock()
		statuses, err := dbos.ListWorkflows(ctx.(dbos.Context),
			dbos.WithFilterStatus(dbos.WorkflowStatusSuccess),
			dbos.WithFilterCreatedBefore(now.Add(-retention)),
			dbos.WithFilterLoadInput(false),
			dbos.WithFilterLoadOutput(false),
		)
		if err != nil {
			return nil, toAppErr(err, "list the old successful workflows")
		}
		ids := make([]string, len(statuses))
		for i, s := range statuses {
			ids[i] = s.ID
		}
		return ids, nil
	}, dbos.WithStepName("list"))
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	if err := dbos.DeleteWorkflows(ctx, ids); err != nil {
		return 0, toAppErr(err, "delete the old successful workflows")
	}
	a.logger.Info(ctx, "deleted old successful workflows", slog.Int("count", len(ids)))
	return len(ids), nil
}

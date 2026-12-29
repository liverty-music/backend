// Package main provides the sales-reminders CronJob entry point.
//
// The job runs approximately every 15 minutes. Each run scans the ticket
// sales, discovered and the Organizer's, for milestones (application open,
// 24h before close, lottery-result day) that became due since the last scan,
// applies quiet-hours logic, checks the sent-log, and starts a
// deliver-reminder workflow for each eligible (user, sale, stage).
package main

import (
	"context"
	"log/slog"
	"time"
	_ "time/tzdata" // embed IANA timezone DB; distroless/static has no system tzdata

	"github.com/liverty-music/backend/cmd/job/internal/jobrun"
	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/pkg/analyticslog"
	"github.com/liverty-music/backend/pkg/shutdown"
	"github.com/liverty-music/backend/pkg/telemetry"
	"github.com/pannpers/go-logging/logging"
)

const remindersFallbackShutdownTimeout = 10 * time.Second

func main() {
	jobrun.Main(di.NewBootstrapLogger(), "sales-reminders", run)
}

func run(ctx context.Context, bootLogger *logging.Logger) error {
	bootLogger.Info(ctx, "starting sales-reminders job")

	var app *di.SalesRemindersJobApp
	defer func() {
		timeout := remindersFallbackShutdownTimeout
		if app != nil {
			timeout = app.ShutdownTimeout
		}
		sctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		if err := shutdown.Shutdown(sctx); err != nil {
			bootLogger.Error(context.Background(), "error during shutdown", err)
		}
	}()

	var err error
	app, err = di.InitializeSalesRemindersJobApp(ctx)
	if err != nil {
		return err
	}

	ctx, runSpan := telemetry.StartJobRun(ctx, "sales-reminders")
	defer runSpan.End()

	published, err := app.SalesReminderUC.ScanDueReminders(ctx)
	if err != nil {
		return err
	}

	unfinished := jobrun.Unfinished(ctx, false)

	app.Logger.Info(ctx, "sales-reminders: scan complete", analyticslog.Attrs(analyticslog.TopicJobResult,
		slog.Int("reminders_published", published),
	)...)
	return unfinished
}

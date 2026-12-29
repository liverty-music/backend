package rdb

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"time"

	"cloud.google.com/go/cloudsqlconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-logging/logging"
)

// Database represents the database instance.
type Database struct {
	Pool   *TracedPool
	logger *logging.Logger
	dialer *cloudsqlconn.Dialer
}

// poolConfigOf returns the pgxpool configuration of the database settings:
// the connection limits and lifetimes that fit the DB's max_connections budget
// and Cloud SQL's maintenance restarts.
func poolConfigOf(dbCfg config.DatabaseConfig) (*pgxpool.Config, error) {
	poolConfig, err := pgxpool.ParseConfig(dbCfg.GetDSN())
	if err != nil {
		return nil, fmt.Errorf("failed to parse pgxpool config: %w", err)
	}
	// MaxConns: upper limit on open connections per pod.
	// Sized to fit within the DB's max_connections budget when multiple pods run concurrently.
	// For db-f1-micro (max_connections=25), dev overlay sets this to 5 per pod.
	poolConfig.MaxConns = int32(dbCfg.MaxOpenConns)

	// MinConns: warm idle connections kept ready to avoid cold-start latency.
	// Kept low (default 2) to reserve DB slots for other workloads and pods.
	poolConfig.MinConns = int32(dbCfg.MaxIdleConns)

	// MaxConnLifetime: maximum duration a connection lives before being recycled.
	// Set to 30 min (default) to ensure periodic recycling for server-side resource hygiene
	// and graceful handling of Cloud SQL maintenance restarts.
	// With IAM auth, the Cloud SQL Go Connector auto-refreshes tokens for new connections,
	// so this does not need to be shorter than the 60-minute token lifetime.
	poolConfig.MaxConnLifetime = time.Duration(dbCfg.ConnMaxLifetime) * time.Second

	// MaxConnIdleTime: idle timeout for connections beyond MinConns.
	// Connections idle longer than this are closed, freeing DB slots for other workloads.
	// Set to 10 min (default) to balance slot efficiency with reconnection overhead.
	poolConfig.MaxConnIdleTime = time.Duration(dbCfg.MaxConnIdleTime) * time.Second

	// HealthCheckPeriod: interval for validating idle connections.
	// Detects stale connections from Cloud SQL restarts or network interruptions (PSC).
	poolConfig.HealthCheckPeriod = time.Duration(dbCfg.HealthCheckPeriod) * time.Second

	return poolConfig, nil
}

// New creates a new database instance and waits, for up to startupBudget,
// until the database answers a ping.
func New(ctx context.Context, dbCfg config.DatabaseConfig, isLocal bool, logger *logging.Logger, opts ...PoolOption) (*Database, error) {
	poolConfig, err := poolConfigOf(dbCfg)
	if err != nil {
		return nil, err
	}

	var dialer *cloudsqlconn.Dialer
	if !isLocal {
		opts := []cloudsqlconn.Option{
			cloudsqlconn.WithIAMAuthN(),
			// Use Private Service Connect (PSC) for non-local environments (dev, stg, prod)
			cloudsqlconn.WithDefaultDialOptions(cloudsqlconn.WithPSC()),
			// Nothing reads the connector's own metrics, and they cannot show
			// what runs out here (Postgres connection slots, which a client
			// takes after the dial). The exporter also logs an ERROR line on
			// every run of a Job and, without roles/monitoring.metricWriter,
			// a PermissionDenied.
			cloudsqlconn.WithBuiltInMetrics(false),
		}

		d, err := cloudsqlconn.NewDialer(ctx, opts...)
		if err != nil {
			return nil, fmt.Errorf("failed to create cloud sql connector dialer: %w", err)
		}
		dialer = d

		// Configure pgx to use the dialer
		poolConfig.ConnConfig.DialFunc = func(dialCtx context.Context, _ string, _ string) (net.Conn, error) {
			return d.Dial(dialCtx, dbCfg.InstanceConnectionName)
		}
	}

	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		if dialer != nil {
			_ = dialer.Close()
		}
		return nil, fmt.Errorf("failed to create pgxpool: %w", err)
	}

	database := &Database{
		Pool:   NewTracedPool(pool, dbCfg.Name, dbCfg.Host, opts...),
		logger: logger,
		dialer: dialer,
	}

	// Wait for a database that is briefly unreachable instead of exiting.
	if err := waitForDatabase(ctx, database.Ping, logger, wallClock{}); err != nil {
		_ = database.Close()
		return nil, err
	}

	logger.Info(ctx, "Database connection established successfully",
		slog.String("host", dbCfg.Host),
		slog.Int("port", dbCfg.Port),
		slog.String("database", dbCfg.Name),
		slog.Int("max_open_conns", dbCfg.MaxOpenConns),
		slog.Int("max_idle_conns", dbCfg.MaxIdleConns),
		slog.Int("conn_max_lifetime_s", dbCfg.ConnMaxLifetime),
		slog.Int("max_conn_idle_time_s", dbCfg.MaxConnIdleTime),
		slog.Int("health_check_period_s", dbCfg.HealthCheckPeriod),
	)

	return database, nil
}

const pingTimeout = 5 * time.Second

// Ping verifies the database connection.
func (d *Database) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()

	if err := d.Pool.Ping(ctx); err != nil {
		return fmt.Errorf("failed to ping database: %w", err)
	}

	return nil
}

// Close closes the database connection.
func (d *Database) Close() error {
	d.logger.Info(context.Background(), "Closing database connection")
	if d.Pool != nil {
		d.Pool.Close()
	}
	if d.dialer != nil {
		if err := d.dialer.Close(); err != nil {
			d.logger.Error(context.Background(), "Failed to close database dialer", err)
			return err
		}
	}

	return nil
}

// Package telemetry provides OpenTelemetry tracing and metrics setup.
package telemetry

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-logging/logging"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
)

// SetupTelemetry initializes OpenTelemetry tracing and metrics, then returns
// a closer that shuts down both providers. When the OTLP endpoint is empty,
// providers are created without exporters (local development).
func SetupTelemetry(ctx context.Context, telCfg config.TelemetryConfig, environment string, logger *logging.Logger) (io.Closer, error) {
	res, err := newResource(ctx, telCfg, environment)
	if err != nil {
		return nil, err
	}

	// OpenTelemetry's default error handler writes plain lines to stderr,
	// which are recorded at ERROR. The trace exporter tries an export again when
	// the connection breaks. The metric exporter (v1.48.0) does not: the next
	// export carries the current counts, but the gauge values of the failed one
	// are lost.
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		logger.Warn(context.Background(), "OpenTelemetry error", slog.Any("error", err))
	}))

	// Propagator — explicit W3C TraceContext.
	otel.SetTextMapPropagator(propagation.TraceContext{})

	// TracerProvider
	tp, err := setupTracerProvider(ctx, telCfg, res)
	if err != nil {
		return nil, err
	}
	otel.SetTracerProvider(tp)

	// MeterProvider
	mp, err := setupMeterProvider(ctx, telCfg, res)
	if err != nil {
		return nil, err
	}
	otel.SetMeterProvider(mp)

	return &telemetryCloser{
		tracerProvider: tp,
		meterProvider:  mp,
		logger:         logger,
	}, nil
}

// newResource describes this process to the telemetry backend.
//
// The instance id is the host name, which in Kubernetes is the Pod name.
// Several processes report one service name (the API servers, and the replicas
// of a Deployment), and without an id of their own they write to one time
// series, whose points Cloud Monitoring then rejects.
func newResource(ctx context.Context, telCfg config.TelemetryConfig, environment string) (*resource.Resource, error) {
	instance, err := os.Hostname()
	if err != nil {
		return nil, fmt.Errorf("read host name for the telemetry instance id: %w", err)
	}

	res, err := resource.New(ctx,
		resource.WithAttributes(
			semconv.ServiceNameKey.String(telCfg.ServiceName),
			semconv.ServiceInstanceIDKey.String(instance),
			semconv.ServiceVersionKey.String(telCfg.ServiceVersion),
			semconv.DeploymentEnvironmentKey.String(environment),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("create telemetry resource: %w", err)
	}

	return res, nil
}

func setupTracerProvider(ctx context.Context, telCfg config.TelemetryConfig, res *resource.Resource) (*sdktrace.TracerProvider, error) {
	sampler := sdktrace.ParentBased(clientRootDrop{root: sdktrace.TraceIDRatioBased(telCfg.SamplerRatio)})

	opts := []sdktrace.TracerProviderOption{
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sampler),
	}

	if telCfg.OTLPEndpoint != "" {
		exporter, err := otlptracehttp.New(ctx,
			otlptracehttp.WithEndpoint(telCfg.OTLPEndpoint),
			otlptracehttp.WithInsecure(),
		)
		if err != nil {
			return nil, fmt.Errorf("create OTLP trace exporter: %w", err)
		}
		opts = append(opts, sdktrace.WithBatcher(exporter))
	}

	return sdktrace.NewTracerProvider(opts...), nil
}

func setupMeterProvider(ctx context.Context, telCfg config.TelemetryConfig, res *resource.Resource) (*sdkmetric.MeterProvider, error) {
	opts := []sdkmetric.Option{
		sdkmetric.WithResource(res),
	}

	if telCfg.OTLPEndpoint != "" {
		exporter, err := otlpmetrichttp.New(ctx,
			otlpmetrichttp.WithEndpoint(telCfg.OTLPEndpoint),
			otlpmetrichttp.WithInsecure(),
		)
		if err != nil {
			return nil, fmt.Errorf("create OTLP metric exporter: %w", err)
		}
		opts = append(opts, sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exporter)))
	}

	return sdkmetric.NewMeterProvider(opts...), nil
}

// telemetryCloser shuts down both the TracerProvider and MeterProvider.
type telemetryCloser struct {
	tracerProvider *sdktrace.TracerProvider
	meterProvider  *sdkmetric.MeterProvider
	logger         *logging.Logger
}

// flushTimeout bounds the last export of a stopping process. The collector is
// in the same cluster and answers within milliseconds. When it is away, the
// trace exporter would try again for 30 seconds, the whole shutdown time of some
// processes, and the database would not be closed.
const flushTimeout = 5 * time.Second

// Close exports the pending traces and metrics and shuts down both providers,
// within flushTimeout. It always returns nil: a collector that is away, as while
// its own Pod is replaced in the same rollout, costs the last telemetry of the
// process but none of its work, so the failure is logged at WARNING.
func (tc *telemetryCloser) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), flushTimeout)
	defer cancel()

	// At the same time, so that traces that cannot be exported do not use up
	// the time of the metrics.
	var wg sync.WaitGroup
	for signal, shutdown := range map[string]func(context.Context) error{
		"traces":  tc.tracerProvider.Shutdown,
		"metrics": tc.meterProvider.Shutdown,
	} {
		wg.Go(func() {
			if err := shutdown(ctx); err != nil {
				tc.logger.Warn(ctx, "the last telemetry of the process was not exported",
					slog.String("signal", signal), slog.String("error", err.Error()))
			}
		})
	}
	wg.Wait()
	return nil
}

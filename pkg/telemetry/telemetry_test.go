package telemetry_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/liverty-music/backend/pkg/config"
	"github.com/liverty-music/backend/pkg/telemetry"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
)

func TestSetupTelemetry(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		telCfg      config.TelemetryConfig
		environment string
	}{
		{
			name: "setup without OTLP endpoint",
			telCfg: config.TelemetryConfig{
				ServiceName:    "test-service",
				ServiceVersion: "1.0.0",
				SamplerRatio:   1.0,
			},
			environment: "local",
		},
		{
			name: "setup with default config values",
			telCfg: config.TelemetryConfig{
				ServiceName:    "go-backend-scaffold",
				ServiceVersion: "1.0.0",
				SamplerRatio:   1.0,
			},
			environment: "development",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			closer, err := telemetry.SetupTelemetry(context.Background(), tt.telCfg, tt.environment, testLogger(t))
			require.NoError(t, err)
			require.NotNil(t, closer)

			err = closer.Close()
			assert.NoError(t, err)
		})
	}
}

func TestSetupTelemetry_SamplerRatio(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		samplerRatio float64
	}{
		{name: "ratio 1.0 samples all", samplerRatio: 1.0},
		{name: "ratio 0.5 samples half", samplerRatio: 0.5},
		{name: "ratio 0.0 samples none", samplerRatio: 0.0},
		{name: "ratio 0.1 for production", samplerRatio: 0.1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			telCfg := config.TelemetryConfig{
				ServiceName:    "test-sampler",
				ServiceVersion: "1.0.0",
				SamplerRatio:   tt.samplerRatio,
			}

			closer, err := telemetry.SetupTelemetry(context.Background(), telCfg, "test", testLogger(t))
			require.NoError(t, err)
			t.Cleanup(func() { _ = closer.Close() })

			// Verify the global tracer provider is set and functional.
			tp := otel.GetTracerProvider()
			require.NotNil(t, tp)

			tracer := tp.Tracer("test")
			_, span := tracer.Start(context.Background(), "test-span")
			require.NotNil(t, span)

			roSpan, ok := span.(sdktrace.ReadOnlySpan)
			if ok && tt.samplerRatio == 1.0 {
				assert.True(t, roSpan.SpanContext().IsSampled(), "ratio 1.0 should always sample")
			}

			span.End()
		})
	}
}

// @spec components/infrastructure/backend/process/metrics-export "Two servers of one service"
func TestNewResource_IdentifiesTheInstance(t *testing.T) {
	t.Parallel()

	host, err := os.Hostname()
	require.NoError(t, err)

	res, err := telemetry.NewResource(context.Background(), config.TelemetryConfig{ServiceName: "liverty-music-backend"}, "prod")
	require.NoError(t, err)

	got, ok := res.Set().Value(semconv.ServiceInstanceIDKey)
	require.True(t, ok, "without an instance id the processes of one service share their time series")
	assert.Equal(t, host, got.AsString())
}

func testLogger(t *testing.T) *logging.Logger {
	t.Helper()
	logger, err := logging.New()
	require.NoError(t, err)
	return logger
}

// An error OpenTelemetry reports, such as a failed export, is not an ERROR.
// The test replaces os.Stderr and the global error handler, so it does not run
// in parallel.
//
// @spec components/infrastructure/backend/process/structured-logging "Telemetry export fails"
func TestSetupTelemetry_ErrorHandler(t *testing.T) {
	buf := &bytes.Buffer{}
	logger, err := logging.New(logging.WithWriter(buf), logging.WithFormat(logging.FormatJSON))
	require.NoError(t, err)
	closer, err := telemetry.SetupTelemetry(context.Background(), config.TelemetryConfig{ServiceName: "test"}, "test", logger)
	require.NoError(t, err)
	defer func() { assert.NoError(t, closer.Close()) }()

	otel.Handle(errors.New("failed to upload metrics"))

	assert.Contains(t, buf.String(), `"level":"WARN"`)
	assert.Contains(t, buf.String(), "failed to upload metrics")
}

// The test replaces the global providers, so it does not run
// in parallel.
//
// @spec components/infrastructure/backend/process/structured-logging "Collector away during a stop"
func TestSetupTelemetry_CloseWithoutCollector(t *testing.T) {
	// away refuses connections, as the collector's Service without a Pod does.
	away := httptest.NewServer(http.NotFoundHandler())
	away.Close()
	// silent accepts a request and never answers it.
	release := make(chan struct{})
	silent := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer silent.Close()
	defer close(release)

	for _, tt := range []struct{ name, url string }{
		{name: "the collector refuses the connection", url: away.URL},
		{name: "the collector does not answer", url: silent.URL},
	} {
		t.Run(tt.name, func(t *testing.T) {
			buf := &syncBuffer{}
			logger, err := logging.New(logging.WithWriter(buf), logging.WithFormat(logging.FormatJSON))
			require.NoError(t, err)
			closer, err := telemetry.SetupTelemetry(t.Context(), config.TelemetryConfig{
				ServiceName:  "test",
				SamplerRatio: 1,
				OTLPEndpoint: strings.TrimPrefix(tt.url, "http://"),
			}, "test", logger)
			require.NoError(t, err)
			_, span := otel.Tracer("test").Start(t.Context(), "pending")
			span.End()
			counter, err := otel.Meter("test").Int64Counter("pending")
			require.NoError(t, err)
			counter.Add(t.Context(), 1)

			start := time.Now()
			require.NoError(t, closer.Close(), "a process logs an error of its shutdown at ERROR")

			assert.Less(t, time.Since(start), 8*time.Second, "the database is still to be closed")
			assert.Contains(t, buf.String(), `"signal":"metrics"`)
			assert.Contains(t, buf.String(), `"level":"WARN"`)
			assert.NotContains(t, buf.String(), `"level":"ERROR"`)
		})
	}
}

// syncBuffer is a bytes.Buffer safe for the exporters' goroutines, one of which
// may still log after Close gave up waiting for it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Package main cannot be imported, so this test is in-package.
package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/telemetry"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// Not parallel: it installs a global tracer provider.
func TestDiscoverArtists_OneTracePerArtist(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	logger, err := logging.New(logging.WithWriter(io.Discard))
	require.NoError(t, err)

	artists := []*entity.Artist{{ID: "a1"}, {ID: "a2"}, {ID: "a3"}}
	seen := map[trace.TraceID]bool{}
	runCtx, run := telemetry.StartJobRun(context.Background(), "sales-phase-discovery")
	result := discoverArtists(runCtx, logger, artists, func(ctx context.Context, _ *entity.Artist) error {
		seen[trace.SpanContextFromContext(ctx).TraceID()] = true
		return nil
	})
	run.End()

	assert.Equal(t, discoverResult{Attempted: 3}, result)
	var items int
	for _, s := range recorder.Ended() {
		if s.Name() != "ticket_sale_search.artist" {
			continue
		}
		items++
		assert.True(t, seen[s.SpanContext().TraceID()], "the search runs in its item trace")
		require.Len(t, s.Links(), 1)
		assert.Equal(t, run.SpanContext().SpanID(), s.Links()[0].SpanContext.SpanID(), "linked to the run")
	}
	assert.Equal(t, 3, items)
	assert.Len(t, seen, 3, "each artist has its own trace")
}

func TestDiscoverArtists_StopsAfterConsecutiveFailures(t *testing.T) {
	t.Parallel()

	logger, err := logging.New(logging.WithWriter(io.Discard))
	require.NoError(t, err)

	artists := []*entity.Artist{{ID: "a1"}, {ID: "a2"}, {ID: "a3"}, {ID: "a4"}, {ID: "a5"}, {ID: "a6"}}
	result := discoverArtists(context.Background(), logger, artists, func(_ context.Context, artist *entity.Artist) error {
		if artist.ID == "a1" {
			return nil
		}
		return errors.New("search failed")
	})

	assert.Equal(t, discoverResult{Attempted: 4, Failed: 3, CircuitBroken: true}, result,
		"the run stops at the third failure in a row and does not reach a5 and a6")
}

// @spec components/infrastructure/backend/process/structured-logging "Normal shutdown"
func TestDiscoverArtists_AskedToStop(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	logger, err := logging.New(logging.WithWriter(&logs), logging.WithFormat(logging.FormatJSON))
	require.NoError(t, err)
	ctx, stop := context.WithCancel(context.Background())

	result := discoverArtists(ctx, logger, []*entity.Artist{{ID: "a1"}, {ID: "a2"}, {ID: "a3"}}, func(ctx context.Context, artist *entity.Artist) error {
		if artist.ID == "a2" {
			stop()
		}
		return ctx.Err()
	})

	assert.Equal(t, discoverResult{Attempted: 1}, result, "the search the stop cut off is left to the next run")
	assert.Empty(t, logs.String())
}

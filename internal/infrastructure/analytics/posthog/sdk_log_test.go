package posthog_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/infrastructure/analytics/posthog"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/usecase"
)

// An event PostHog refuses writes nothing at ERROR, the SDK's own entries
// included: the caller that waits for it gets the error. The test replaces
// os.Stderr, so it does not run in parallel.
//
// @spec components/infrastructure/backend/process/structured-logging "Workflow step tried again"
func TestAnalyticsClient_RefusedEventIsNotLoggedAtError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	logs := testutil.NewSyncBuffer()
	logger, err := logging.New(logging.WithWriter(logs), logging.WithFormat(logging.FormatJSON))
	require.NoError(t, err)

	stderr := testutil.CaptureStderr(t, func() {
		client, newErr := posthog.New(server.URL, "phc_test", "test", "v0", logger)
		require.NoError(t, newErr)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err = client.CaptureAndWait(ctx, usecase.AnalyticsEvent{
			Name: usecase.EventTicketAdmitted, UUID: uuid.NewString(), Time: time.Now(), DistinctID: uuid.NewString(),
		})
		require.NoError(t, client.Close())
	})

	require.Error(t, err)
	assert.Empty(t, stderr)
	assert.Contains(t, logs.String(), `"msg":"posthog SDK"`)
	assert.NotContains(t, logs.String(), `"level":"ERROR"`)
}

// The SDK reports a dropped event and a failed request with Errorf.
func TestAnalyticsClient_SDKErrorsAreWarnings(t *testing.T) {
	t.Parallel()
	logs := testutil.NewSyncBuffer()
	logger, err := logging.New(logging.WithWriter(logs), logging.WithFormat(logging.FormatJSON))
	require.NoError(t, err)

	posthog.NewSDKLog(logger).Errorf("%d messages dropped after %d attempts", 1, 10)

	assert.Contains(t, logs.String(), `"level":"WARN"`)
	assert.Contains(t, logs.String(), "1 messages dropped after 10 attempts")
}

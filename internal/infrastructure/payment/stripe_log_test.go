package payment_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/infrastructure/payment"
	"github.com/liverty-music/backend/internal/testutil"
)

// A call that Stripe fails writes nothing at ERROR, the SDK's own entries
// included: a workflow step makes it again. The test replaces os.Stderr, so it
// does not run in parallel.
//
// @spec components/infrastructure/backend/process/structured-logging "Admin needed while a step is tried again"
func TestStripeClient_FailedCallIsNotLoggedAtError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"type":"api_error","message":"down"}}`)
	}))
	defer server.Close()
	logs := testutil.NewSyncBuffer()
	logger, err := logging.New(logging.WithWriter(logs), logging.WithFormat(logging.FormatJSON))
	require.NoError(t, err)
	provider := payment.NewStripeCardAuthorizationProviderForTest("sk_test_x", server.URL, payment.LotteryCardAuthorizationPolicy, logger)

	stderr := testutil.CaptureStderr(t, func() {
		err = provider.Release(context.Background(), "pi_1")
	})

	require.ErrorIs(t, err, apperr.ErrUnavailable)
	assert.Empty(t, stderr)
	assert.Contains(t, logs.String(), `"msg":"stripe SDK"`, "the SDK's entry goes through the application logger")
	assert.NotContains(t, logs.String(), `"level":"ERROR"`)
}

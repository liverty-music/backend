package posthog

import (
	posthogsdk "github.com/posthog/posthog-go/v2"

	"github.com/pannpers/go-logging/logging"
)

// NewWithEnqueuer exposes the unexported newWithEnqueuer constructor to
// tests in the posthog_test package so they can inject a fake enqueuer.
func NewWithEnqueuer(client Enqueuer, process, appVersion string, logger *logging.Logger) *AnalyticsClient {
	return newWithEnqueuer(client, newAnswers(), process, appVersion, logger)
}

// Enqueuer re-exports the unexported enqueuer interface so tests can
// declare a fake that satisfies it.
type Enqueuer = enqueuer

// TracePropertyKey re-exports the unexported tracePropertyKey constant
// so tests can assert that injected trace_id properties land under the
// expected key without duplicating the literal.
const TracePropertyKey = tracePropertyKey

// NewFeatureFlagEvaluatorWith exposes the unexported
// newFeatureFlagEvaluatorWith constructor to tests so they can inject a
// fake flag evaluator.
var NewFeatureFlagEvaluatorWith = newFeatureFlagEvaluatorWith

// FlagEvaluator re-exports the unexported flagEvaluator interface so tests
// can declare a fake that satisfies it.
type FlagEvaluator = flagEvaluator

// NewSDKLog is the logger the client gives the PostHog SDK.
func NewSDKLog(logger *logging.Logger) posthogsdk.Logger { return sdkLog{logger} }

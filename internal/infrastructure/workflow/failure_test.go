package workflow_test

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stripe/stripe-go/v87"

	"github.com/liverty-music/backend/internal/infrastructure/workflow"
)

// @spec components/infrastructure/backend/process/durable-workflows "Payment provider error"
func TestStoredMessage_StripeErrorKeepsNoClientSecret(t *testing.T) {
	t.Parallel()
	stripeErr := &stripe.Error{
		Type:           stripe.ErrorTypeAPI,
		Code:           stripe.ErrorCodeRateLimit,
		HTTPStatusCode: 429,
		RequestID:      "req_123",
		Msg:            "too many requests",
		PaymentIntent:  &stripe.PaymentIntent{ID: "pi_1", ClientSecret: "pi_1_secret_do_not_store"},
	}
	err := apperr.Wrap(fmt.Errorf("capture: %w", stripeErr), codes.Unavailable, "capture the payment")

	got := workflow.StoredMessage(err)

	assert.NotContains(t, got, "pi_1_secret_do_not_store")
	assert.Contains(t, got, "type=api_error")
	assert.Contains(t, got, "code=rate_limit")
	assert.Contains(t, got, "status=429")
	assert.Contains(t, got, "request_id=req_123")
}

func TestToAppErr_DatabaseConnectionFailureIsUnavailable(t *testing.T) {
	t.Parallel()
	refused := &pgconn.ConnectError{Config: &pgconn.Config{}}

	err := workflow.ToAppErr(fmt.Errorf("connect: %w", refused), "connect the workflow client")

	assert.ErrorIs(t, err, apperr.ErrUnavailable)
}

// A statement the database ends on its side is one the caller tries again; any
// other refusal is not.
func TestToAppErr_DatabaseErrors(t *testing.T) {
	t.Parallel()

	for sqlState, want := range map[string]error{
		"57P01": apperr.ErrUnavailable, // admin_shutdown: a maintenance or failover
		"40P01": apperr.ErrUnavailable, // deadlock_detected
		"42501": apperr.ErrInternal,    // insufficient_privilege
	} {
		assert.ErrorIs(t, workflow.ToAppErr(&pgconn.PgError{Code: sqlState}, "start"), want, sqlState)
	}
}

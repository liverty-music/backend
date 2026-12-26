package workflow_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/usecase"
)

func TestRetryDelay_MaxInterval(t *testing.T) {
	t.Parallel()
	// After many failures, as through a long outage of the payment provider.
	const tries = 40

	limited := usecase.NewStepOptions(usecase.WithMaxInterval(time.Minute))
	assert.Equal(t, time.Minute, workflow.RetryDelay(limited, tries))
	assert.Equal(t, time.Second, workflow.RetryDelay(limited, 1))
	assert.Greater(t, workflow.RetryDelay(usecase.NewStepOptions(), tries), time.Minute, "a step without the option waits longer")
}

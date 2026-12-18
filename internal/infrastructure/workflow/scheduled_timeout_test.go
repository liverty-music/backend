package workflow_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/liverty-music/backend/internal/infrastructure/workflow"
)

// A scheduled run counts its timeout from its scheduled time, so a run that a
// restarted worker recovers does not get a fresh timeout.
//
// @spec components/infrastructure/backend/process/durable-workflows "Deadline passed"
func TestScheduledTimeout_IsCountedFromTheScheduledTime(t *testing.T) {
	t.Parallel()
	scheduled := time.Date(2026, 12, 18, 3, 0, 0, 0, time.UTC)

	assert.Equal(t, 10*time.Minute, workflow.ScheduledTimeout(scheduled, time.Hour, scheduled.Add(50*time.Minute)), "10 minutes are left after a recovery at minute 50")
	assert.Equal(t, time.Duration(0), workflow.ScheduledTimeout(scheduled, time.Hour, scheduled.Add(2*time.Hour)), "a run recovered after its deadline has no time left")
}

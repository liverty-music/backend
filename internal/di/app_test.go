package di_test

import (
	"testing"

	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/stretchr/testify/assert"
)

// The process of one API serves no listener of another audience, so a call for
// it finds nothing that answers.
// @spec components/infrastructure/backend/process/database-privileges "Call for another audience"
func TestListenersOf(t *testing.T) {
	t.Parallel()

	for workload, want := range map[string][]string{
		config.WorkloadFan:       {"consumer", "webhook"},
		config.WorkloadAdmin:     {"admin"},
		config.WorkloadOrganizer: {"organizer"},
		config.WorkloadReception: {"reception"},
		// Local development runs as every workload at once.
		"": {"consumer", "admin", "organizer", "reception", "webhook"},
	} {
		assert.Equal(t, want, di.ListenersOf(workload), "workload %q", workload)
	}
}

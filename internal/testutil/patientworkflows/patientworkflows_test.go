package patientworkflows_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/testutil/patientworkflows"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

func TestNew_AwaitsAtLeastTheWaitLimit(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ asked, want time.Duration }{
		"the wait of a call from an app": {8 * time.Second, patientworkflows.WaitLimit},
		"a longer wait":                  {5 * time.Minute, 5 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			workflows := ucmocks.NewMockWorkflows(t)
			workflows.EXPECT().Await(t.Context(), "workflow-1", tt.want, nil).Return(nil).Once()

			require.NoError(t, patientworkflows.New(workflows).Await(t.Context(), "workflow-1", tt.asked, nil))
		})
	}
}

// Package patientworkflows provides a workflow client that waits longer than
// production does, for tests that run a use case against a real workflow engine.
//
// A use case that answers with a workflow's result waits only as long as the
// apps wait for a call, 8 seconds, and then fails with Unavailable while the
// workflow goes on. A test on a busy machine can need longer, and would report
// that answer as a defect of the code it tests.
package patientworkflows

import (
	"context"
	"time"

	"github.com/liverty-music/backend/internal/usecase"
)

// WaitLimit is the shortest time a client of this package waits for a
// workflow. It only bounds how long a broken workflow takes to fail its test.
const WaitLimit = 60 * time.Second

// New returns workflows with every Await waiting at least [WaitLimit]. The
// workflows themselves, their deadlines included, are unchanged.
func New(workflows usecase.Workflows) usecase.Workflows {
	return client{workflows}
}

type client struct{ usecase.Workflows }

// Await implements [usecase.Workflows].
func (c client) Await(ctx context.Context, id string, timeout time.Duration, out any) error {
	return c.Workflows.Await(ctx, id, max(timeout, WaitLimit), out)
}

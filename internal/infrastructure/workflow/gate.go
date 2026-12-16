package workflow

import (
	"sync"
	"time"
)

// stepGate counts the step attempts running in a Runtime, so a stop can wait
// for them. DBOS records no step once its context is cancelled, not even one
// that succeeded, so a step still running then runs again in the next worker
// and repeats its effect (an email, a push, a payment).
type stepGate struct {
	mu      sync.Mutex
	closed  bool
	running sync.WaitGroup
}

// enter counts one step attempt and reports whether it may run: false once
// the gate is closed. Every true is followed by one leave.
func (g *stepGate) enter() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	g.running.Add(1)
	return true
}

func (g *stepGate) leave() { g.running.Done() }

// drain closes the gate and waits up to timeout for the attempts that entered
// it. It reports whether all of them left.
func (g *stepGate) drain(timeout time.Duration) bool {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()

	done := make(chan struct{})
	go func() {
		g.running.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

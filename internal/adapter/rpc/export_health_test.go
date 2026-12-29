package rpc

import "time"

// SetClock replaces the handler's time source for testing.
func (h *HealthCheckHandler) SetClock(now func() time.Time) { h.now = now }

// SetTimes replaces how long a result answers probes and how long one check
// may take, so a test can run a scenario in less time than production's.
func (h *HealthCheckHandler) SetTimes(ttl, checkTimeout time.Duration) {
	h.ttl, h.checkTimeout = ttl, checkTimeout
}

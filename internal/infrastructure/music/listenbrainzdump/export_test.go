package listenbrainzdump

import "time"

// SetStallTimeout shortens how long a download may send nothing.
func SetStallTimeout(s *Source, d time.Duration) { s.stallTimeout = d }

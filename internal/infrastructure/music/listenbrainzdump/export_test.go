package listenbrainzdump

import "time"

// SetStallTimeout shortens how long a download may send nothing.
func SetStallTimeout(s *Source, d time.Duration) { s.stallTimeout = d }

// SetMetadataTimeout shortens how long a directory listing may take.
func SetMetadataTimeout(s *Source, d time.Duration) { s.metadataTimeout = d }

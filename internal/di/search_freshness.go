package di

import (
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/config"
)

// searchFreshness is the concert search skip windows of the environment.
func searchFreshness(gcp *config.GCPConfig) usecase.SearchFreshness {
	return usecase.SearchFreshness{
		CacheTTL:        gcp.SearchCacheTTL(),
		DiscoveryWindow: gcp.SearchDiscoveryWindow(),
		QuietAfter:      gcp.SearchQuietAfter(),
		QuietTTL:        gcp.SearchQuietTTL(),
	}
}

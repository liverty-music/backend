package fanarttv

import (
	"net/http"
	"time"
)

// NewHeroSourceForTest returns a HeroSource that fetches from host instead of
// fanart.tv's image host, with the given time limit, so a test can point it at
// a local TLS server.
func NewHeroSourceForTest(transport http.RoundTripper, host string, timeout time.Duration) *HeroSource {
	s := newHeroSource(transport, host)
	s.timeout = timeout
	return s
}

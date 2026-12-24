package api

import (
	"strconv"
	"time"
)

// DefaultCacheMaxAge is the max-age for index reads when Options.CacheMaxAge
// is zero. It matches the 10s sync interval in the documented systemd unit.
const DefaultCacheMaxAge = 10 * time.Second

// cacheNoStore is the policy for everything that is not a cacheable index
// read: errors, /v1/health (the live RPC tip), the upgrade stream, /metrics
// and unknown paths.
const cacheNoStore = "no-store"

// cacheControl is the policy for a successful index read (etagEligible
// paths): public, so a shared cache or CDN may keep it, for as long as the
// index cannot have moved. A negative CacheMaxAge sends no-cache, which still
// lets a cache store the response but makes it revalidate with the ETag.
//
// A response depends on the network the request selected, and that choice is
// in the URL's network query parameter, so each network is already a separate
// cache key. The response also names it in X-Index-Network.
func (s *Server) cacheControl() string {
	d := s.options.CacheMaxAge
	switch {
	case d < 0:
		return "no-cache"
	case d == 0:
		d = DefaultCacheMaxAge
	}
	return "public, max-age=" + strconv.FormatInt(int64(d/time.Second), 10)
}

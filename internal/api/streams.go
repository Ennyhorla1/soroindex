package api

import (
	"net"
	"sync"
)

// streamSet counts the open upgrade streams, in total and per peer IP, so a
// cheap request cannot hold unbounded goroutines and database polls.
type streamSet struct {
	mu    sync.Mutex
	total int
	perIP map[string]int
}

// peerIP is the host part of a remote address.
func peerIP(remote string) string {
	ip, _, err := net.SplitHostPort(remote)
	if err != nil {
		return remote
	}
	return ip
}

// acquire takes a slot for ip unless a cap is reached; a cap of 0 is off.
// Every successful acquire must be paired with a release.
func (t *streamSet) acquire(ip string, maxTotal, maxPerIP int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if (maxTotal > 0 && t.total >= maxTotal) || (maxPerIP > 0 && t.perIP[ip] >= maxPerIP) {
		return false
	}
	if t.perIP == nil {
		t.perIP = map[string]int{}
	}
	t.total++
	t.perIP[ip]++
	return true
}

func (t *streamSet) release(ip string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.total--
	if t.perIP[ip]--; t.perIP[ip] <= 0 {
		delete(t.perIP, ip)
	}
}

// open is the number of streams currently open.
func (t *streamSet) open() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.total
}

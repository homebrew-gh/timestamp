package api

import (
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

var ErrRateLimited = errors.New("rate limit exceeded")

const (
	rateLimiterMaxKeys       = 32768
	rateLimiterSweepInterval = 10 * time.Second
)

type rateLimiter struct {
	mu        sync.Mutex
	buckets   map[string][]time.Time
	lastSweep time.Time
}

func newRateLimiter() *rateLimiter {
	return &rateLimiter{buckets: make(map[string][]time.Time)}
}

// Allow checks and records an event under key within window using a sliding window.
func (rl *rateLimiter) Allow(key string, now time.Time, limit int, window time.Duration) bool {
	_, ok := rl.Reserve(key, now, limit, window)
	return ok
}

// Reserve atomically checks limit and records a reservation timestamp in one critical
// section so concurrent callers cannot overshoot limit (INVARIANTS.md Rule 17 / R3-N12).
func (rl *rateLimiter) Reserve(key string, now time.Time, limit int, window time.Duration) (time.Time, bool) {
	if limit <= 0 {
		return time.Time{}, true
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()
	rl.maybeSweepLocked(now, window)

	kept := rl.pruneKeyLocked(key, now.Add(-window))
	if len(kept) >= limit {
		rl.buckets[key] = kept
		return time.Time{}, false
	}
	kept = append(kept, now)
	rl.buckets[key] = kept
	rl.capBucketsLocked(key)
	return now, true
}

// Release removes a single matching reservation timestamp previously returned by Reserve
// (used when a credential check succeeds or aborts with 503 ErrServiceBusy).
func (rl *rateLimiter) Release(key string, token time.Time) {
	if token.IsZero() {
		return
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()
	arr := rl.buckets[key]
	if len(arr) == 0 {
		return
	}
	for i := len(arr) - 1; i >= 0; i-- {
		if arr[i].Equal(token) {
			arr = append(arr[:i], arr[i+1:]...)
			break
		}
	}
	if len(arr) == 0 {
		delete(rl.buckets, key)
	} else {
		rl.buckets[key] = arr
	}
}

// Check returns true if key currently has fewer than limit events inside window,
// without recording an event.
func (rl *rateLimiter) Check(key string, now time.Time, limit int, window time.Duration) bool {
	if limit <= 0 {
		return true
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()
	rl.maybeSweepLocked(now, window)

	kept := rl.pruneKeyLocked(key, now.Add(-window))
	if len(kept) == 0 {
		delete(rl.buckets, key)
		return true
	}
	rl.buckets[key] = kept
	return len(kept) < limit
}

// Record appends an event under key.
func (rl *rateLimiter) Record(key string, now time.Time, window time.Duration) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	rl.maybeSweepLocked(now, window)

	kept := rl.pruneKeyLocked(key, now.Add(-window))
	kept = append(kept, now)
	rl.buckets[key] = kept
	rl.capBucketsLocked(key)
}

// Sweep removes all empty/expired buckets relative to now-window.
func (rl *rateLimiter) Sweep(now time.Time, window time.Duration) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	rl.sweepLocked(now, window)
}

// Len returns the number of keys currently retained in the limiter (for tests).
func (rl *rateLimiter) Len() int {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return len(rl.buckets)
}

func (rl *rateLimiter) pruneKeyLocked(key string, cutoff time.Time) []time.Time {
	prev := rl.buckets[key]
	if len(prev) == 0 {
		return nil
	}
	kept := prev[:0]
	for _, ts := range prev {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	return kept
}

func (rl *rateLimiter) maybeSweepLocked(now time.Time, window time.Duration) {
	if rl.lastSweep.IsZero() {
		rl.lastSweep = now
		return
	}
	// Sweep only on a timer (never scanning large maps on every request: R3-N13).
	if now.Sub(rl.lastSweep) >= rateLimiterSweepInterval {
		rl.sweepLocked(now, window)
	}
}

func (rl *rateLimiter) capBucketsLocked(keepKey string) {
	if len(rl.buckets) <= rateLimiterMaxKeys {
		return
	}
	removed := 0
	for k := range rl.buckets {
		if k == keepKey {
			continue
		}
		delete(rl.buckets, k)
		removed++
		if len(rl.buckets) <= rateLimiterMaxKeys || removed >= 8 {
			break
		}
	}
}

func (rl *rateLimiter) sweepLocked(now time.Time, window time.Duration) {
	rl.lastSweep = now
	cutoff := now.Add(-window)
	for k := range rl.buckets {
		kept := rl.pruneKeyLocked(k, cutoff)
		if len(kept) == 0 {
			delete(rl.buckets, k)
		} else {
			rl.buckets[k] = kept
		}
	}
}

func parseTrustedProxyCIDRs(raw []string, trustProxy bool) []*net.IPNet {
	if !trustProxy {
		return nil
	}
	list := raw
	if len(list) == 0 {
		list = []string{"127.0.0.1/32", "::1/128"}
	}
	var out []*net.IPNet
	for _, item := range list {
		s := strings.TrimSpace(item)
		if s == "" {
			continue
		}
		if strings.Contains(s, "/") {
			if _, ipn, err := net.ParseCIDR(s); err == nil {
				out = append(out, ipn)
			}
		} else if ip := net.ParseIP(s); ip != nil {
			bits := 128
			if ip.To4() != nil {
				ip = ip.To4()
				bits = 32
			}
			out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
		}
	}
	return out
}

func ipInNets(ip net.IP, nets []*net.IPNet) bool {
	if ip == nil {
		return false
	}
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func parsePeerIP(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	return net.ParseIP(host)
}

func normalizeClientIP(ip net.IP) string {
	if ip == nil {
		return "unknown"
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	// Group IPv6 addresses by /64 prefix to prevent single-host /64 rotation (R3-N12).
	v6 := ip.To16()
	if v6 == nil {
		return ip.String()
	}
	return v6.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// isTrustedProxyRequest returns true only when trustProxy is set and r.RemoteAddr
// matches a configured trusted proxy CIDR.
func isTrustedProxyRequest(r *http.Request, trustProxy bool, trusted []*net.IPNet) bool {
	if !trustProxy || len(trusted) == 0 {
		return false
	}
	return ipInNets(parsePeerIP(r), trusted)
}

// clientIPFromRequest extracts the real client IP cleanly: forwarded headers are
// ignored unless r.RemoteAddr is inside trusted, ALL X-Forwarded-For header lines
// are joined and scanned right-to-left (R3-N13), and IPv6 addresses are grouped by /64 (R3-N12).
func clientIPFromRequest(r *http.Request, trustProxy bool, trusted []*net.IPNet) string {
	peerIP := parsePeerIP(r)
	if isTrustedProxyRequest(r, trustProxy, trusted) {
		var parts []string
		for _, line := range r.Header.Values("X-Forwarded-For") {
			for _, p := range strings.Split(line, ",") {
				if trimmed := strings.TrimSpace(p); trimmed != "" {
					parts = append(parts, trimmed)
				}
			}
		}
		for i := len(parts) - 1; i >= 0; i-- {
			if ip := net.ParseIP(parts[i]); ip != nil {
				if !ipInNets(ip, trusted) {
					return normalizeClientIP(ip)
				}
			}
		}
	}
	if peerIP != nil {
		return normalizeClientIP(peerIP)
	}
	if r.RemoteAddr != "" {
		return r.RemoteAddr
	}
	return "unknown"
}

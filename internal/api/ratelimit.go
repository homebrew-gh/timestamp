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

type rateLimiter struct {
	mu      sync.Mutex
	buckets map[string][]time.Time
	ops     int
}

func newRateLimiter() *rateLimiter {
	return &rateLimiter{buckets: make(map[string][]time.Time)}
}

// Allow checks and records an event under key within window using a sliding window.
func (rl *rateLimiter) Allow(key string, now time.Time, limit int, window time.Duration) bool {
	if limit <= 0 {
		return true
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()
	rl.maybeSweepLocked(now, window)

	kept := rl.pruneKeyLocked(key, now.Add(-window))
	if len(kept) >= limit {
		rl.buckets[key] = kept
		return false
	}
	kept = append(kept, now)
	rl.buckets[key] = kept
	return true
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
	rl.ops++
	if rl.ops >= 256 || len(rl.buckets) > 1024 {
		rl.ops = 0
		rl.sweepLocked(now, window)
	}
}

func (rl *rateLimiter) sweepLocked(now time.Time, window time.Duration) {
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

// isTrustedProxyRequest returns true only when trustProxy is set and r.RemoteAddr
// matches a configured trusted proxy CIDR.
func isTrustedProxyRequest(r *http.Request, trustProxy bool, trusted []*net.IPNet) bool {
	if !trustProxy || len(trusted) == 0 {
		return false
	}
	return ipInNets(parsePeerIP(r), trusted)
}

// clientIPFromRequest extracts the real client IP cleanly: forwarded headers are
// ignored unless r.RemoteAddr is inside trusted, and X-Forwarded-For is scanned
// from RIGHT to LEFT returning the right-most IP not in trusted (Must-Fix B10).
func clientIPFromRequest(r *http.Request, trustProxy bool, trusted []*net.IPNet) string {
	peerIP := parsePeerIP(r)
	if isTrustedProxyRequest(r, trustProxy, trusted) {
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				cand := strings.TrimSpace(parts[i])
				if ip := net.ParseIP(cand); ip != nil {
					if !ipInNets(ip, trusted) {
						return ip.String()
					}
				}
			}
		}
	}
	if peerIP != nil {
		return peerIP.String()
	}
	if r.RemoteAddr != "" {
		return r.RemoteAddr
	}
	return "unknown"
}

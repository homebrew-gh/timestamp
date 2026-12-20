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

type rateEntry struct {
	ts  time.Time
	exp time.Time
}

type rateLimiter struct {
	mu           sync.Mutex
	buckets      map[string][]rateEntry
	bounded      bool
	maxKeys      int
	lastSweep    time.Time
	lastCapSweep time.Time
}

func newRateLimiter() *rateLimiter {
	return &rateLimiter{
		buckets: make(map[string][]rateEntry),
		bounded: true,
		maxKeys: rateLimiterMaxKeys,
	}
}

func newUnboundedRateLimiter() *rateLimiter {
	return &rateLimiter{
		buckets: make(map[string][]rateEntry),
		bounded: false,
	}
}

func (rl *rateLimiter) SetMaxKeys(n int) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if n < 0 {
		n = 0
	}
	rl.maxKeys = n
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
	rl.maybeSweepLocked(now)

	kept, existed := rl.pruneKeyLocked(key, now)
	if !existed && rl.bounded && rl.maxKeys > 0 && len(rl.buckets) >= rl.maxKeys {
		if now.Sub(rl.lastCapSweep) >= time.Second {
			rl.sweepLocked(now)
			rl.lastCapSweep = now
		}
		if len(rl.buckets) >= rl.maxKeys {
			return time.Time{}, false
		}
	}
	if len(kept) >= limit {
		rl.buckets[key] = kept
		return time.Time{}, false
	}
	kept = append(kept, rateEntry{ts: now, exp: now.Add(window)})
	rl.buckets[key] = kept
	return now, true
}

// ReserveTwo atomically checks and reserves slots in two keys under one lock.
func (rl *rateLimiter) ReserveTwo(k1 string, lim1 int, w1 time.Duration, k2 string, lim2 int, w2 time.Duration, now time.Time) (t1, t2 time.Time, ok bool) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	rl.maybeSweepLocked(now)

	var kept1, kept2 []rateEntry
	if lim1 > 0 && k1 != "" {
		var ex1 bool
		kept1, ex1 = rl.pruneKeyLocked(k1, now)
		if !ex1 && rl.bounded && rl.maxKeys > 0 && len(rl.buckets) >= rl.maxKeys {
			if now.Sub(rl.lastCapSweep) >= time.Second {
				rl.sweepLocked(now)
				rl.lastCapSweep = now
			}
			if len(rl.buckets) >= rl.maxKeys {
				return time.Time{}, time.Time{}, false
			}
		}
		if len(kept1) >= lim1 {
			rl.buckets[k1] = kept1
			return time.Time{}, time.Time{}, false
		}
	}
	if lim2 > 0 && k2 != "" {
		var ex2 bool
		kept2, ex2 = rl.pruneKeyLocked(k2, now)
		extra := 0
		if lim1 > 0 && k1 != "" && k1 != k2 && rl.buckets[k1] == nil {
			extra = 1
		}
		if !ex2 && rl.bounded && rl.maxKeys > 0 && len(rl.buckets)+extra >= rl.maxKeys {
			if now.Sub(rl.lastCapSweep) >= time.Second {
				rl.sweepLocked(now)
				rl.lastCapSweep = now
			}
			if len(rl.buckets)+extra >= rl.maxKeys {
				return time.Time{}, time.Time{}, false
			}
		}
		if len(kept2) >= lim2 {
			if len(kept1) > 0 {
				rl.buckets[k1] = kept1
			}
			rl.buckets[k2] = kept2
			return time.Time{}, time.Time{}, false
		}
	}
	if lim1 > 0 && k1 != "" {
		kept1 = append(kept1, rateEntry{ts: now, exp: now.Add(w1)})
		rl.buckets[k1] = kept1
		t1 = now
	}
	if lim2 > 0 && k2 != "" {
		kept2 = append(kept2, rateEntry{ts: now, exp: now.Add(w2)})
		rl.buckets[k2] = kept2
		t2 = now
	}
	return t1, t2, true
}

// Release removes a single matching reservation timestamp previously returned by Reserve.
func (rl *rateLimiter) Release(key string, token time.Time) {
	if token.IsZero() || key == "" {
		return
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()
	rl.releaseLocked(key, token)
}

func (rl *rateLimiter) ReleaseTwo(k1 string, t1 time.Time, k2 string, t2 time.Time) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if !t1.IsZero() && k1 != "" {
		rl.releaseLocked(k1, t1)
	}
	if !t2.IsZero() && k2 != "" {
		rl.releaseLocked(k2, t2)
	}
}

func (rl *rateLimiter) releaseLocked(key string, token time.Time) {
	arr := rl.buckets[key]
	if len(arr) == 0 {
		return
	}
	for i := len(arr) - 1; i >= 0; i-- {
		if arr[i].ts.Equal(token) {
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

// Check returns true if key currently has fewer than limit live events, without recording.
func (rl *rateLimiter) Check(key string, now time.Time, limit int, _ time.Duration) bool {
	if limit <= 0 {
		return true
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()
	rl.maybeSweepLocked(now)

	kept, _ := rl.pruneKeyLocked(key, now)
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
	rl.maybeSweepLocked(now)

	kept, existed := rl.pruneKeyLocked(key, now)
	if !existed && rl.bounded && rl.maxKeys > 0 && len(rl.buckets) >= rl.maxKeys {
		rl.sweepLocked(now)
		if len(rl.buckets) >= rl.maxKeys {
			return
		}
	}
	kept = append(kept, rateEntry{ts: now, exp: now.Add(window)})
	rl.buckets[key] = kept
}

// Sweep removes all empty/expired buckets relative to now.
func (rl *rateLimiter) Sweep(now time.Time, _ time.Duration) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	rl.sweepLocked(now)
}

// Len returns the number of keys currently retained in the limiter (for tests).
func (rl *rateLimiter) Len() int {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return len(rl.buckets)
}

func (rl *rateLimiter) pruneKeyLocked(key string, now time.Time) ([]rateEntry, bool) {
	prev, existed := rl.buckets[key]
	if !existed || len(prev) == 0 {
		return nil, existed
	}
	kept := prev[:0]
	for _, ent := range prev {
		if ent.exp.After(now) {
			kept = append(kept, ent)
		}
	}
	return kept, true
}

func (rl *rateLimiter) maybeSweepLocked(now time.Time) {
	if rl.lastSweep.IsZero() {
		rl.lastSweep = now
		return
	}
	// Sweep only on a timer (never scanning large maps on every request: R3-N13).
	if now.Sub(rl.lastSweep) >= rateLimiterSweepInterval {
		rl.sweepLocked(now)
	}
}

func (rl *rateLimiter) sweepLocked(now time.Time) {
	rl.lastSweep = now
	for k := range rl.buckets {
		kept, _ := rl.pruneKeyLocked(k, now)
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

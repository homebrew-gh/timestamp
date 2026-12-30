package outbound

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

const (
	DefaultMaxRedirects      = 5
	DefaultConnectTimeout    = 10 * time.Second
	DefaultTLSHandshake      = 10 * time.Second
	DefaultResponseHeader    = 15 * time.Second
	DefaultRequestTimeout    = 20 * time.Second
	DefaultTranscribeTimeout = 10 * time.Minute

	MaxBodyFeedBytes         = 2 << 20  // 2 MiB
	MaxBodyWeatherBytes      = 2 << 20  // 2 MiB
	MaxBodyOTSBytes          = 1 << 20  // 1 MiB
	MaxBodyTranscribeBytes   = 10 << 20 // 10 MiB
	MaxBodyNotificationBytes = 64 << 10 // 64 KiB
)

var (
	ErrSchemeNotAllowed = errors.New("outbound url scheme not allowed")
	ErrAddressBlocked   = errors.New("outbound address blocked by policy")
	ErrTooManyRedirects = errors.New("too many redirects")
	ErrBodyTooLarge     = errors.New("response body exceeds limit")
)

// Exact 26 blocked prefixes from SCHEMA.md §10.4 + homebrew-server IPv6 parity (100::/64, 3fff::/20).
var blockedPrefixes = mustParsePrefixes([]string{
	"0.0.0.0/8",
	"10.0.0.0/8",
	"100.64.0.0/10",
	"127.0.0.0/8",
	"169.254.0.0/16",
	"172.16.0.0/12",
	"192.0.0.0/24",
	"192.0.2.0/24",
	"192.168.0.0/16",
	"198.18.0.0/15",
	"198.51.100.0/24",
	"203.0.113.0/24",
	"224.0.0.0/4",
	"240.0.0.0/4",
	"::/128",
	"::1/128",
	"64:ff9b::/96",
	"64:ff9b:1::/48",
	"100::/64",
	"2001::/32",
	"2001:db8::/32",
	"2002::/16",
	"3fff::/20",
	"fc00::/7",
	"fe80::/10",
	"ff00::/8",
})

func mustParsePrefixes(list []string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, s := range list {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// IPAllowed checks SCHEMA.md §10.4 rule for user-supplied URLs: unmaps IPv4-in-IPv6 first,
// requires a valid global unicast address not in any of the 24 blocked CIDRs.
func IPAllowed(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() {
		return false
	}
	for _, p := range blockedPrefixes {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

// Policy configures an SSRF-protected outbound client or dialer.
type Policy struct {
	UserSupplied             bool
	AllowLocalEntries        []string
	AllowCredentialsOverHTTP bool
	ProxyURL                 *url.URL
	MaxRedirects             int
	Timeout                  time.Duration
}

type parsedAllowlist struct {
	ips   map[netip.Addr]bool
	cidrs []netip.Prefix
	hosts map[string]bool
}

func compileAllowlist(entries []string) parsedAllowlist {
	al := parsedAllowlist{
		ips:   make(map[netip.Addr]bool),
		hosts: make(map[string]bool),
	}
	for _, raw := range entries {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			al.cidrs = append(al.cidrs, p)
			continue
		}
		if ip, err := netip.ParseAddr(s); err == nil {
			al.ips[ip.Unmap()] = true
			continue
		}
		if h, _, err := net.SplitHostPort(s); err == nil && h != "" {
			if ip, err := netip.ParseAddr(h); err == nil {
				if ip.Zone() == "" {
					al.ips[ip.Unmap()] = true
				}
				continue
			}
			s = h
		}
		al.hosts[strings.ToLower(strings.TrimSuffix(s, "."))] = true
	}
	return al
}

func (al parsedAllowlist) allows(targetHost string, ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	if IPAllowed(ip) {
		return true
	}
	if al.ips[ip] {
		return true
	}
	for _, c := range al.cidrs {
		if c.Contains(ip) {
			return true
		}
	}
	h := strings.ToLower(strings.TrimSuffix(targetHost, "."))
	if h != "" && al.hosts[h] {
		// Only match hostname allowlist when targetHost isn't a different IP literal.
		if _, err := netip.ParseAddr(h); err != nil {
			return true
		}
	}
	return false
}

// DialContext dials network/addr enforcing IPAllowed (and admin allowlist if UserSupplied==false)
// at actual connection time via net.Dialer.Control.
func DialContext(ctx context.Context, policy Policy, network, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	var al parsedAllowlist
	if !policy.UserSupplied {
		al = compileAllowlist(policy.AllowLocalEntries)
	}
	d := &net.Dialer{
		Timeout:   DefaultConnectTimeout,
		KeepAlive: 30 * time.Second,
		Control: func(_, rawAddr string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(rawAddr)
			if err != nil {
				return fmt.Errorf("%w: invalid address %q", ErrAddressBlocked, rawAddr)
			}
			ip := ap.Addr().Unmap()
			if policy.UserSupplied {
				if !IPAllowed(ip) {
					return fmt.Errorf("%w: %s", ErrAddressBlocked, ip)
				}
				return nil
			}
			if !al.allows(host, ip) {
				return fmt.Errorf("%w: %s", ErrAddressBlocked, ip)
			}
			return nil
		},
	}
	return d.DialContext(ctx, network, addr)
}

// NewClient builds an *http.Client implementing all SCHEMA.md §10.4 requirements:
// no env proxy, http/https only, dial-time Control IP checks, max 5 redirects with
// credential-header stripping on scheme/host/port changes, and §10.4 timeouts.
func NewClient(policy Policy) *http.Client {
	timeout := policy.Timeout
	if timeout <= 0 {
		timeout = DefaultRequestTimeout
	}
	maxRedir := policy.MaxRedirects
	if maxRedir <= 0 {
		maxRedir = DefaultMaxRedirects
	}

	// Servers like Whisper send no headers until the work is done, so a long
	// request (transcription) waits for headers as long as it may run at all.
	headerTimeout := DefaultResponseHeader
	if timeout > DefaultRequestTimeout {
		headerTimeout = timeout
	}

	var proxyFn func(*http.Request) (*url.URL, error)
	if !policy.UserSupplied && policy.ProxyURL != nil {
		u := *policy.ProxyURL
		proxyFn = http.ProxyURL(&u)
	}

	tr := &http.Transport{
		Proxy:                 proxyFn, // explicitly nil unless admin configured proxy; never ProxyFromEnvironment
		TLSHandshakeTimeout:   DefaultTLSHandshake,
		ResponseHeaderTimeout: headerTimeout,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConns:          16,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return DialContext(ctx, policy, network, addr)
		},
	}

	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxRedir {
				return ErrTooManyRedirects
			}
			if req == nil || req.URL == nil {
				return ErrSchemeNotAllowed
			}
			sc := strings.ToLower(req.URL.Scheme)
			if sc != "http" && sc != "https" {
				return fmt.Errorf("%w: %q", ErrSchemeNotAllowed, req.URL.Scheme)
			}
			if len(via) > 0 {
				prev := via[len(via)-1]
				if originChanged(prev.URL, req.URL) {
					stripSensitiveHeaders(req.Header)
				}
			}
			return nil
		},
	}
}

func originChanged(a, b *url.URL) bool {
	if a == nil || b == nil {
		return true
	}
	if !strings.EqualFold(a.Scheme, b.Scheme) {
		return true
	}
	if !strings.EqualFold(a.Hostname(), b.Hostname()) {
		return true
	}
	if effectivePort(a) != effectivePort(b) {
		return true
	}
	return false
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

func stripSensitiveHeaders(h http.Header) {
	if h == nil {
		return
	}
	for _, k := range []string{"Authorization", "Cookie", "Proxy-Authorization", "X-Api-Key", "Api-Key"} {
		h.Del(k)
	}
}

// ReadBodyLimited reads up to max bytes from r, returning ErrBodyTooLarge if r holds more.
func ReadBodyLimited(r io.Reader, max int64) ([]byte, error) {
	if max <= 0 {
		return nil, ErrBodyTooLarge
	}
	lr := io.LimitReader(r, max+1)
	b, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%w: limit %d bytes", ErrBodyTooLarge, max)
	}
	return b, nil
}

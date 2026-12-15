package outbound

import (
	"bytes"
	"net/netip"
	"testing"
)

func TestIPAllowedBlockedCIDRsAndMappedV4(t *testing.T) {
	cases := []struct {
		ip   string
		want bool
	}{
		{"93.184.216.34", true},
		{"2606:2800:220:1:248:1893:25c8:1946", true},
		{"127.0.0.1", false},
		{"::ffff:127.0.0.1", false},
		{"::ffff:169.254.169.254", false},
		{"10.0.0.1", false},
		{"172.16.0.1", false},
		{"192.168.1.1", false},
		{"100.64.0.1", false},
		{"169.254.169.254", false},
		{"198.18.0.1", false},
		{"224.0.0.1", false},
		{"240.0.0.1", false},
		{"::", false},
		{"::1", false},
		{"64:ff9b::1", false},
		{"64:ff9b:1::1", false},
		{"2001::1", false},
		{"2001:db8::1", false},
		{"2002::1", false},
		{"fc00::1", false},
		{"fd12:3456:789a::1", false},
		{"fe80::1", false},
		{"ff02::1", false},
	}
	for _, tc := range cases {
		addr := netip.MustParseAddr(tc.ip)
		if got := IPAllowed(addr); got != tc.want {
			t.Errorf("IPAllowed(%s) = %v, want %v", tc.ip, got, tc.want)
		}
	}
}

func TestReadBodyLimited(t *testing.T) {
	b, err := ReadBodyLimited(bytes.NewReader([]byte("hello")), 5)
	if err != nil || string(b) != "hello" {
		t.Fatalf("exact limit failed: %q err=%v", b, err)
	}
	if _, err := ReadBodyLimited(bytes.NewReader([]byte("hello!")), 5); err == nil {
		t.Fatalf("expected ErrBodyTooLarge")
	}

	cl := NewClient(Policy{UserSupplied: true})
	if _, err := cl.Get("file:///etc/passwd"); err == nil {
		t.Fatalf("expected file scheme to be refused")
	}
}

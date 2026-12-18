package storage

import (
	"net"
	"testing"
)

func TestBlockedIP(t *testing.T) {
	cases := map[string]bool{
		"169.254.169.254": true, // metadata cloud
		"fe80::1":         true,
		"0.0.0.0":         true,
		"::":              true,
		"224.0.0.1":       true,
		"127.0.0.1":       false, // loopback boleh (self-hosted)
		"10.0.0.5":        false,
		"192.168.1.10":    false,
		"8.8.8.8":         false,
	}
	for s, want := range cases {
		if got := blockedIP(net.ParseIP(s)); got != want {
			t.Errorf("blockedIP(%s) = %v, want %v", s, got, want)
		}
	}
}

func TestSafeDialerRejectsLinkLocal(t *testing.T) {
	d := SafeDialer(0)
	if _, err := d.Dial("tcp", "169.254.169.254:80"); err == nil {
		t.Fatal("link-local dial must be rejected")
	}
}

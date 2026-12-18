package storage

import (
	"errors"
	"net"
	"testing"
)

func TestBlockedIP(t *testing.T) {
	cases := map[string]bool{
		"169.254.169.254":        true, // metadata cloud
		"fe80::1":                true,
		"0.0.0.0":                true,
		"::":                     true,
		"224.0.0.1":              true,
		"127.0.0.1":              false, // loopback boleh (self-hosted)
		"10.0.0.5":               false,
		"192.168.1.10":           false,
		"8.8.8.8":                false,
		"::ffff:169.254.169.254": true,
		"::ffff:0.0.0.0":         true,
		"ff02::1":                true,
		"::1":                    false,
		"fd00:ec2::254":          true,
		"100.100.100.200":        true,
		"0.1.2.3":                true,
		"255.255.255.255":        true,
	}
	for s, want := range cases {
		if got := blockedIP(net.ParseIP(s)); got != want {
			t.Errorf("blockedIP(%s) = %v, want %v", s, got, want)
		}
	}
}

func TestBlockedIPNil(t *testing.T) {
	if !blockedIP(nil) {
		t.Error("nil IP must be blocked")
	}
}

func TestSafeDialerRejectsLinkLocal(t *testing.T) {
	d := SafeDialer(0)
	_, err := d.Dial("tcp", "169.254.169.254:80")
	if err == nil {
		t.Fatal("link-local dial must be rejected")
	}
	if !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("want ErrBlockedAddress, got %v", err)
	}
}

func TestSafeDialerAllowsLoopback(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	go func() {
		if c, err := ln.Accept(); err == nil {
			c.Close()
		}
	}()
	c, err := SafeDialer(0).Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("loopback dial must succeed: %v", err)
	}
	c.Close()
}

package storage

import (
	"errors"
	"fmt"
	"net"
	"syscall"
	"time"
)

// ErrBlockedAddress dibungkus oleh error dialer saat tujuan ditolak guard.
var ErrBlockedAddress = errors.New("storage: destination address is blocked")

var (
	blockedNets = mustCIDRs("0.0.0.0/8", "255.255.255.255/32", "100.100.100.200/32", "fd00:ec2::254/128")
)

func mustCIDRs(cidrs ...string) []*net.IPNet {
	var out []*net.IPNet
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			panic(err)
		}
		out = append(out, n)
	}
	return out
}

// blockedIP true untuk alamat yang tidak pernah sah sebagai tujuan backup (metadata cloud
// termasuk AWS IPv6 dan Alibaba, 0.0.0.0/8, broadcast, link-local, multicast).
// Loopback dan jaringan privat sengaja diizinkan karena Vaultory self-hosted.
func blockedIP(ip net.IP) bool {
	if ip == nil || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return true
	}
	for _, n := range blockedNets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// SafeDialer memeriksa alamat yang sudah di-resolve tepat sebelum koneksi dibuat (tahan DNS rebinding).
//
// Setiap klien keluar (termasuk http.Transport) wajib memakai dialer ini lewat Transport.DialContext
// dan tidak boleh memakai Proxy; bila tidak, guard memeriksa alamat proxy, bukan alamat tujuan.
func SafeDialer(timeout time.Duration) *net.Dialer {
	return &net.Dialer{
		Timeout: timeout,
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			if blockedIP(net.ParseIP(host)) {
				return fmt.Errorf("%w: %s", ErrBlockedAddress, host)
			}
			return nil
		},
	}
}

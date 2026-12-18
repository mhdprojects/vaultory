package storage

import (
	"fmt"
	"net"
	"syscall"
	"time"
)

// blockedIP true untuk alamat yang tidak pernah sah sebagai tujuan backup (metadata cloud, unspecified, multicast).
// Loopback dan jaringan privat sengaja diizinkan karena Vaultory self-hosted.
func blockedIP(ip net.IP) bool {
	return ip == nil || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast()
}

// SafeDialer memeriksa alamat yang sudah di-resolve tepat sebelum koneksi dibuat (tahan DNS rebinding).
func SafeDialer(timeout time.Duration) *net.Dialer {
	return &net.Dialer{
		Timeout: timeout,
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			if blockedIP(net.ParseIP(host)) {
				return fmt.Errorf("connection to %s is not allowed", host)
			}
			return nil
		},
	}
}

//go:build !windows

package main

// runAsService selalu (false, 0) di luar Windows: systemd menjalankan proses biasa yang dihentikan dengan SIGTERM.
func runAsService(string) (handled bool, exitCode int) { return false, 0 }

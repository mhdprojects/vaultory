// Package worker menjalankan eksekusi backup: runner, pool, recovery, dan maintenance.
package worker

import "time"

// Backoff = min(max, initial * 2^(attempt-1)) dengan jitter ±20% (rnd ∈ [0,1)), tidak pernah melebihi max.
func Backoff(attempt int, initial, max time.Duration, rnd func() float64) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := initial
	for i := 1; i < attempt && d < max; i++ {
		d *= 2
	}
	if d > max {
		d = max
	}
	factor := 0.8 + 0.4*rnd()
	d = time.Duration(float64(d) * factor)
	if d > max {
		d = max
	}
	return d
}

package worker

import (
	"testing"
	"time"
)

func TestBackoffGrowsAndCaps(t *testing.T) {
	mid := func() float64 { return 0.5 } // jitter faktor 1.0
	init, max := 30*time.Second, 900*time.Second
	want := []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second, 240 * time.Second, 480 * time.Second, 900 * time.Second, 900 * time.Second}
	for i, w := range want {
		if got := Backoff(i+1, init, max, mid); got != w {
			t.Errorf("attempt %d: got %v, want %v", i+1, got, w)
		}
	}
}

func TestBackoffJitterRange(t *testing.T) {
	init, max := 100*time.Second, time.Hour
	if got := Backoff(1, init, max, func() float64 { return 0 }); got != 80*time.Second {
		t.Errorf("min jitter = %v", got)
	}
	if got := Backoff(1, init, max, func() float64 { return 1 }); got != 120*time.Second {
		t.Errorf("max jitter = %v", got)
	}
	if got := Backoff(1, 900*time.Second, 900*time.Second, func() float64 { return 1 }); got != 900*time.Second {
		t.Errorf("jitter must not exceed max, got %v", got)
	}
}

func TestBackoffHugeAttemptDoesNotOverflow(t *testing.T) {
	if got := Backoff(200, 30*time.Second, 900*time.Second, func() float64 { return 0.5 }); got != 900*time.Second {
		t.Errorf("got %v", got)
	}
	if got := Backoff(0, 30*time.Second, 900*time.Second, func() float64 { return 0.5 }); got != 30*time.Second {
		t.Errorf("attempt 0 treated as 1, got %v", got)
	}
}

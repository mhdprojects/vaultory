package auth

import (
	"testing"
	"time"
)

func TestLimiterBlocksAfterMaxFailuresThenExpires(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := NewLimiter(3, 15*time.Minute)
	l.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if !l.Allowed("1.2.3.4") {
			t.Fatalf("should be allowed before failure %d", i)
		}
		l.Fail("1.2.3.4")
	}
	if l.Allowed("1.2.3.4") {
		t.Fatal("must be blocked after 3 failures")
	}
	if !l.Allowed("5.6.7.8") {
		t.Fatal("other key must be unaffected")
	}
	now = now.Add(16 * time.Minute)
	if !l.Allowed("1.2.3.4") {
		t.Fatal("must be allowed after window passes")
	}
}

func TestLimiterReset(t *testing.T) {
	l := NewLimiter(1, time.Hour)
	l.Fail("k")
	l.Reset("k")
	if !l.Allowed("k") {
		t.Fatal("reset must clear failures")
	}
}

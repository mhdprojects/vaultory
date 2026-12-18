package domain

import (
	"testing"
	"time"
)

func TestTimeRoundTripAndOrdering(t *testing.T) {
	a := time.Date(2026, 1, 2, 3, 4, 5, 999, time.FixedZone("X", 7*3600))
	s := FormatTime(a)
	if s != "2026-01-01T20:04:05Z" { // 03:04:05 +07:00 = 20:04:05 UTC hari sebelumnya
		t.Fatalf("unexpected format %q", s)
	}
	got, err := ParseTime(s)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(a.Truncate(time.Second)) {
		t.Errorf("round trip mismatch: %v vs %v", got, a)
	}
	early, late := FormatTime(a), FormatTime(a.Add(time.Hour))
	if !(early < late) {
		t.Errorf("string order must match time order: %q %q", early, late)
	}
}

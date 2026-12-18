package retention

import (
	"testing"
	"time"
)

var now = time.Date(2026, 6, 30, 12, 0, 0, 0, time.UTC)

func items(daysAgo ...int) []Item {
	out := make([]Item, len(daysAgo))
	for i, d := range daysAgo {
		out[i] = Item{ID: string(rune('a' + i)), Created: now.AddDate(0, 0, -d)}
	}
	return out
}

func ids(in []Item) string {
	s := ""
	for _, i := range in {
		s += i.ID
	}
	return s
}

func ptr(n int) *int { return &n }

func TestKeepLast(t *testing.T) {
	got := Select(items(0, 1, 2, 3, 4), Policy{KeepLast: ptr(2)}, now)
	if ids(got) != "cde" {
		t.Fatalf("got %q, want cde", ids(got))
	}
}

func TestKeepDays(t *testing.T) {
	got := Select(items(0, 5, 10, 40), Policy{KeepDays: ptr(30)}, now)
	if ids(got) != "d" {
		t.Fatalf("got %q, want d", ids(got))
	}
}

func TestCombinedPolicyDeletesIfEitherViolated(t *testing.T) {
	got := Select(items(0, 1, 2, 3, 100), Policy{KeepLast: ptr(4), KeepDays: ptr(30)}, now)
	if ids(got) != "e" {
		t.Fatalf("got %q, want e", ids(got))
	}
	got = Select(items(0, 1, 2, 3), Policy{KeepLast: ptr(2), KeepDays: ptr(30)}, now)
	if ids(got) != "cd" {
		t.Fatalf("got %q, want cd", ids(got))
	}
}

func TestNewestAlwaysProtected(t *testing.T) {
	// semua objek lebih tua dari keep_days: yang terbaru tetap dipertahankan
	got := Select(items(60, 70, 80), Policy{KeepDays: ptr(30)}, now)
	if ids(got) != "bc" {
		t.Fatalf("got %q, want bc (newest protected)", ids(got))
	}
}

func TestUnsortedInputAndInactivePolicy(t *testing.T) {
	in := []Item{{ID: "old", Created: now.AddDate(0, 0, -50)}, {ID: "new", Created: now}, {ID: "mid", Created: now.AddDate(0, 0, -5)}}
	got := Select(in, Policy{KeepLast: ptr(1)}, now)
	if ids(got) != "midold" && ids(got) != "oldmid" {
		t.Fatalf("got %q", ids(got))
	}
	if got := Select(items(0, 100), Policy{}, now); len(got) != 0 {
		t.Fatalf("inactive policy must delete nothing, got %q", ids(got))
	}
	if got := Select(nil, Policy{KeepLast: ptr(1)}, now); len(got) != 0 {
		t.Fatal("empty input")
	}
}

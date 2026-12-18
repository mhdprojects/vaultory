package domain

import "testing"

var allStatuses = []Status{
	StatusQueued, StatusRunning, StatusSucceeded, StatusPartial,
	StatusFailed, StatusCancelled, StatusInterrupted,
}

func TestCanTransitionMatrix(t *testing.T) {
	want := map[Status][]Status{
		StatusQueued:      {StatusRunning, StatusCancelled, StatusFailed},
		StatusRunning:     {StatusSucceeded, StatusPartial, StatusFailed, StatusCancelled, StatusInterrupted},
		StatusSucceeded:   {},
		StatusPartial:     {StatusQueued},
		StatusFailed:      {StatusQueued},
		StatusCancelled:   {},
		StatusInterrupted: {StatusQueued},
	}
	if len(want) != len(allStatuses) {
		t.Fatalf("matrix covers %d statuses, want %d", len(want), len(allStatuses))
	}
	for _, from := range allStatuses {
		allowedSet := map[Status]bool{}
		for _, to := range want[from] {
			allowedSet[to] = true
		}
		for _, to := range allStatuses {
			if got := CanTransition(from, to); got != allowedSet[to] {
				t.Errorf("CanTransition(%s -> %s) = %v, want %v", from, to, got, allowedSet[to])
			}
		}
	}
}

func TestCanTransitionInvalidStatuses(t *testing.T) {
	bogus := []Status{"", "weird", "QUEUED", " queued"}
	for _, b := range bogus {
		for _, s := range allStatuses {
			if CanTransition(b, s) {
				t.Errorf("CanTransition(%q -> %s) must be false", b, s)
			}
			if CanTransition(s, b) {
				t.Errorf("CanTransition(%s -> %q) must be false", s, b)
			}
		}
		if CanTransition(b, b) {
			t.Errorf("CanTransition(%q -> %q) must be false", b, b)
		}
	}
}

func TestStatusValidTerminalAgree(t *testing.T) {
	nonTerminal := map[Status]bool{StatusQueued: true, StatusRunning: true}
	for _, s := range allStatuses {
		if !s.Valid() {
			t.Errorf("%s must be valid", s)
		}
		if got := s.Terminal(); got == nonTerminal[s] {
			t.Errorf("%s Terminal() = %v", s, got)
		}
	}
	for _, b := range []Status{"", "weird", "QUEUED"} {
		if b.Valid() {
			t.Errorf("%q must be invalid", b)
		}
		if b.Terminal() {
			t.Errorf("invalid %q must not be terminal", b)
		}
	}
}

func TestTriggerValid(t *testing.T) {
	for _, tr := range []Trigger{TriggerManual, TriggerSchedule, TriggerRetry} {
		if !tr.Valid() {
			t.Errorf("%s must be valid", tr)
		}
	}
	for _, tr := range []Trigger{"", "x", "MANUAL"} {
		if tr.Valid() {
			t.Errorf("%q must be invalid", tr)
		}
	}
}

func TestDestStatusValid(t *testing.T) {
	for _, d := range []DestStatus{DestPending, DestUploading, DestSucceeded, DestFailed, DestSkipped} {
		if !d.Valid() {
			t.Errorf("%s must be valid", d)
		}
	}
	for _, d := range []DestStatus{"", "weird", "PENDING", "queued"} {
		if d.Valid() {
			t.Errorf("%q must be invalid", d)
		}
	}
}

package domain

import "testing"

func TestCanTransition(t *testing.T) {
	ok := [][2]Status{
		{StatusQueued, StatusRunning}, {StatusQueued, StatusCancelled}, {StatusQueued, StatusFailed},
		{StatusRunning, StatusSucceeded}, {StatusRunning, StatusPartial}, {StatusRunning, StatusFailed},
		{StatusRunning, StatusCancelled}, {StatusRunning, StatusInterrupted},
		{StatusPartial, StatusQueued}, {StatusFailed, StatusQueued}, {StatusInterrupted, StatusQueued},
	}
	for _, p := range ok {
		if !CanTransition(p[0], p[1]) {
			t.Errorf("%s -> %s must be allowed", p[0], p[1])
		}
	}
	bad := [][2]Status{
		{StatusSucceeded, StatusQueued}, {StatusSucceeded, StatusRunning}, {StatusCancelled, StatusQueued},
		{StatusQueued, StatusSucceeded}, {StatusQueued, StatusPartial}, {StatusRunning, StatusQueued},
		{StatusFailed, StatusRunning}, {StatusPartial, StatusSucceeded},
	}
	for _, p := range bad {
		if CanTransition(p[0], p[1]) {
			t.Errorf("%s -> %s must be rejected", p[0], p[1])
		}
	}
}

func TestTerminalAndValid(t *testing.T) {
	for _, s := range []Status{StatusSucceeded, StatusPartial, StatusFailed, StatusCancelled, StatusInterrupted} {
		if !s.Terminal() {
			t.Errorf("%s must be terminal", s)
		}
	}
	for _, s := range []Status{StatusQueued, StatusRunning} {
		if s.Terminal() {
			t.Errorf("%s must not be terminal", s)
		}
	}
	if !StatusQueued.Valid() || Status("weird").Valid() {
		t.Error("Valid wrong")
	}
	if !TriggerManual.Valid() || Trigger("x").Valid() {
		t.Error("Trigger.Valid wrong")
	}
}

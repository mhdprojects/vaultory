package events

import (
	"testing"
	"time"
)

func recv(t *testing.T, ch <-chan Event) Event {
	t.Helper()
	select {
	case e := <-ch:
		return e
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for event")
		return Event{}
	}
}

func TestPublishReachesAllSubscribers(t *testing.T) {
	h := NewHub()
	a, cancelA := h.Subscribe()
	b, cancelB := h.Subscribe()
	defer cancelA()
	defer cancelB()
	h.Publish(Event{Type: "execution.updated", Data: map[string]any{"id": "1"}})
	if recv(t, a).Type != "execution.updated" || recv(t, b).Type != "execution.updated" {
		t.Fatal("both subscribers must receive the event")
	}
}

func TestCancelStopsDelivery(t *testing.T) {
	h := NewHub()
	ch, cancel := h.Subscribe()
	cancel()
	h.Publish(Event{Type: "x"})
	if _, ok := <-ch; ok {
		t.Fatal("channel must be closed after cancel")
	}
	cancel() // idempoten
}

func TestLenTracksSubscribers(t *testing.T) {
	h := NewHub()
	_, cancelA := h.Subscribe()
	_, cancelB := h.Subscribe()
	if h.Len() != 2 {
		t.Fatalf("want 2, got %d", h.Len())
	}
	cancelA()
	cancelA()
	cancelB()
	if h.Len() != 0 {
		t.Fatalf("want 0, got %d", h.Len())
	}
}

func TestSlowSubscriberDoesNotBlockPublisher(t *testing.T) {
	h := NewHub()
	_, cancel := h.Subscribe() // tidak pernah membaca
	defer cancel()
	done := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			h.Publish(Event{Type: "x"})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("publisher blocked by slow subscriber")
	}
}

func TestCloseEndsSubscribers(t *testing.T) {
	h := NewHub()
	ch, cancel := h.Subscribe()
	h.Close()
	if _, ok := <-ch; ok {
		t.Fatal("subscriber channel must be closed")
	}
	cancel() // tidak boleh double close
	cancel()
	h.Close() // idempoten
	if h.Len() != 0 {
		t.Fatalf("want 0 subscribers, got %d", h.Len())
	}
	h.Publish(Event{Type: "x"}) // tidak panic setelah Close
}

func TestSubscribeAfterCloseReturnsClosedChannel(t *testing.T) {
	h := NewHub()
	h.Close()
	ch, cancel := h.Subscribe()
	defer cancel()
	if _, ok := <-ch; ok {
		t.Fatal("subscription after Close must be closed immediately")
	}
	if h.Len() != 0 {
		t.Fatalf("closed hub must not register subscribers, got %d", h.Len())
	}
}

// Package events adalah pub/sub in-process untuk Server-Sent Events.
package events

import "sync"

type Event struct {
	Type string `json:"type"`
	Data any    `json:"data"`
}

type Hub struct {
	mu     sync.Mutex
	subs   map[chan Event]struct{}
	closed bool
}

func NewHub() *Hub { return &Hub{subs: map[chan Event]struct{}{}} }

// Subscribe mengembalikan channel (buffer 64) dan fungsi cancel yang idempoten. Setelah Close, channel yang
// dikembalikan sudah tertutup sehingga pembaca langsung berhenti.
func (h *Hub) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 64)
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		close(ch)
		return ch, func() {}
	}
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			h.mu.Lock()
			// Close mungkin sudah menutup channel ini: tutup hanya bila masih terdaftar (hindari double close).
			if _, ok := h.subs[ch]; ok {
				delete(h.subs, ch)
				close(ch)
			}
			h.mu.Unlock()
		})
	}
}

// Close menutup semua channel subscriber (mengakhiri stream SSE saat shutdown) dan menolak subscription baru.
// Idempoten; Publish setelah Close tidak melakukan apa pun.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for ch := range h.subs {
		delete(h.subs, ch)
		close(ch)
	}
}

// Len mengembalikan jumlah subscriber aktif (untuk observabilitas dan test kebocoran subscriber).
func (h *Hub) Len() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// Publish tidak pernah memblokir: subscriber yang lambat kehilangan event.
func (h *Hub) Publish(e Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- e:
		default:
		}
	}
}

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"vaultory/internal/dashboard"
	"vaultory/internal/events"
)

// sseKeepalive: komentar ping berkala menjaga koneksi tetap hidup di balik proxy.
const sseKeepalive = 25 * time.Second

// sseWriteTimeout membatasi tiap penulisan ke klien: klien yang macet tidak menahan goroutine handler selamanya.
// Deadline per-tulis juga menggantikan WriteTimeout server (bila ada) yang akan memutus stream berumur panjang.
const sseWriteTimeout = 10 * time.Second

func dashboardHandler(svc *dashboard.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s, err := svc.Summary(r.Context())
		if err != nil {
			mapStoreError(w, r, err)
			return
		}
		writeJSON(w, r, http.StatusOK, s)
	}
}

// eventsHandler: Server-Sent Events. Subscribe dilakukan sebelum ": connected" dikirim, sehingga klien yang sudah
// menerima komentar itu dijamin menerima event berikutnya. Hub tidak pernah memblokir (subscriber lambat kehilangan
// event); subscription dilepas saat klien putus, hub menutup channel, atau penulisan gagal.
func eventsHandler(hub *events.Hub, keepalive time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		ch, unsubscribe := hub.Subscribe()
		defer unsubscribe()

		// write menulis satu frame lalu flush; false bila klien tidak bisa ditulisi lagi.
		write := func(frame string) bool {
			if err := rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
				return false
			}
			if _, err := fmt.Fprint(w, frame); err != nil {
				return false
			}
			return rc.Flush() == nil
		}

		h := w.Header()
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-cache")
		h.Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		if err := rc.Flush(); err != nil {
			// Writer tidak mendukung streaming (mis. middleware pembungkus); header sudah terkirim, cukup catat.
			slog.ErrorContext(r.Context(), "api: sse flush unsupported", "err", err)
			return
		}
		if !write(": connected\n\n") {
			return
		}

		beat := time.NewTicker(keepalive)
		defer beat.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-beat.C:
				if !write(": ping\n\n") {
					return
				}
			case ev, open := <-ch:
				if !open {
					return
				}
				// Tipe event berasal dari server, tetapi baris baru akan merusak framing SSE: tolak.
				if ev.Type == "" || strings.ContainsAny(ev.Type, "\r\n") {
					slog.WarnContext(r.Context(), "api: sse event with invalid type dropped")
					continue
				}
				b, err := json.Marshal(ev.Data)
				if err != nil {
					slog.WarnContext(r.Context(), "api: sse event not serialisable", "type", ev.Type, "err", err)
					continue
				}
				if !write("event: " + ev.Type + "\ndata: " + string(b) + "\n\n") {
					return
				}
			}
		}
	}
}

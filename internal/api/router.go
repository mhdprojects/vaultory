package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"

	"vaultory/internal/accounts"
	"vaultory/internal/auth"
	"vaultory/internal/connections"
	"vaultory/internal/dashboard"
	"vaultory/internal/events"
	"vaultory/internal/executions"
	"vaultory/internal/health"
	"vaultory/internal/jobs"
	"vaultory/internal/retention"
	"vaultory/internal/settings"
)

// WorkPool adalah bagian worker pool yang dipakai API (dipenuhi *worker.Pool).
type WorkPool interface {
	Wake()
	Cancel(ctx context.Context, id string) error
}

type Deps struct {
	Auth        *auth.Service
	Accounts    *accounts.Service
	Connections *connections.Store
	Jobs        *jobs.Store
	Execs       *executions.Store
	Health      *health.Service
	Retention   *retention.Service
	Dashboard   *dashboard.Service
	Settings    *settings.Store
	// StagingRetentionDefault: retensi staging (hari) dari config, dipakai bila belum diubah lewat UI.
	StagingRetentionDefault int
	Hub         *events.Hub
	Pool        WorkPool
	Version     string
	PublicURL   string
	// SPA menyajikan frontend tersemat untuk path di luar /api (publik: tanpa requireAuth/CSRF). Nil → 404 JSON.
	SPA http.Handler
}

func NewRouter(d Deps) http.Handler {
	r := chi.NewRouter()
	r.Use(chimw.RequestID, chimw.Recoverer)

	ah := authHandlers{svc: d.Auth}
	r.Route("/api/v1", func(r chi.Router) {
		r.Use(requireCSRF)

		r.Get("/health", func(w http.ResponseWriter, req *http.Request) {
			writeJSON(w, req, http.StatusOK, map[string]any{"status": "ok", "version": d.Version})
		})

		r.Route("/auth", func(r chi.Router) {
			r.Get("/status", ah.status)
			r.Post("/setup", ah.setup)
			r.Post("/login", ah.login)
			r.Group(func(r chi.Router) {
				r.Use(requireAuth(d.Auth, true))
				r.Post("/logout", ah.logout)
				r.Get("/me", ah.me)
				r.Post("/change-password", ah.changePassword)
			})
		})

		if d.Accounts != nil {
			sh := accountHandlers{svc: d.Accounts}
			// callback OAuth publik (dilindungi state sekali-pakai, bukan sesi)
			r.Get("/oauth/gdrive/callback", sh.gdriveCallback)

			r.Group(func(r chi.Router) {
				r.Use(requireAuth(d.Auth))
				r.Route("/storage-accounts", func(r chi.Router) {
					r.Get("/", sh.list)
					r.Post("/", sh.create)
					r.Post("/test", sh.testInput)
					r.Post("/sftp-hostkey", sh.sftpHostKey)
					r.Get("/gdrive/redirect-uri", sh.gdriveRedirectURI)
					r.Route("/{id}", func(r chi.Router) {
						r.Get("/", sh.get)
						r.Put("/", sh.update)
						r.Delete("/", sh.delete)
						r.Post("/test", sh.test)
						r.Post("/gdrive/authorize", sh.gdriveAuthorize)
					})
				})
			})
		}

		r.Group(func(r chi.Router) {
			r.Use(requireAuth(d.Auth))

			if d.Connections != nil {
				ch := connectionHandlers{conns: d.Connections, health: d.Health}
				r.Route("/connections", func(r chi.Router) {
					r.Get("/", ch.list)
					r.Post("/", ch.create)
					r.Post("/test", ch.testInput)
					r.Route("/{id}", func(r chi.Router) {
						r.Get("/", ch.get)
						r.Put("/", ch.update)
						r.Delete("/", ch.delete)
						r.Post("/health-check", ch.checkNow)
						r.Post("/duplicate", ch.duplicate)
						r.Get("/health", ch.history)
					})
				})
			}

			// Semua dependensi wajib ada: run memanggil Pool.Wake setelah Enqueue di-commit (nil → panic).
			if d.Jobs != nil && d.Execs != nil && d.Retention != nil && d.Pool != nil {
				jh := jobHandlers{jobs: d.Jobs, execs: d.Execs, ret: d.Retention, pool: d.Pool}
				r.Route("/jobs", func(r chi.Router) {
					r.Get("/", jh.list)
					r.Post("/", jh.create)
					r.Route("/{id}", func(r chi.Router) {
						r.Get("/", jh.get)
						r.Put("/", jh.update)
						r.Delete("/", jh.delete)
						r.Post("/run", jh.run)
						r.Get("/retention-preview", jh.retentionPreview)
						r.Post("/retention-apply", jh.retentionApply)
					})
				})
			}

			// cancel/retry-upload memanggil Pool (nil → panic), jadi grup eksekusi butuh Execs dan Pool.
			if d.Execs != nil && d.Pool != nil {
				eh := executionHandlers{execs: d.Execs, pool: d.Pool, hub: d.Hub}
				if d.Accounts != nil {
					eh.providers = d.Accounts
				}
				r.Get("/executions", eh.list)
				r.Route("/executions/{id}", func(r chi.Router) {
					r.Get("/", eh.get)
					r.Get("/logs", eh.logs)
					if eh.providers != nil {
						r.Get("/destinations/{destID}/download", eh.download)
					}
					r.Post("/cancel", eh.cancel)
					r.Post("/retry-upload", eh.retryUpload)
				})
			}
			if d.Execs != nil {
				eh := executionHandlers{execs: d.Execs}
				r.Get("/artifacts", eh.artifacts)
			}
			if d.Settings != nil {
				sh := settingsHandlers{store: d.Settings, stagingDefault: d.StagingRetentionDefault}
				r.Get("/settings", sh.get)
				r.Put("/settings", sh.update)
			}
			if d.Dashboard != nil {
				r.Get("/dashboard", dashboardHandler(d.Dashboard))
			}
			if d.Hub != nil {
				// Jangan pasang middleware kompresi/buffering di rute ini: stream harus bisa di-flush.
				r.Get("/events", eventsHandler(d.Hub, sseKeepalive))
			}
		})
	})

	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		if d.SPA != nil && !strings.HasPrefix(req.URL.Path, "/api/") && req.URL.Path != "/api" {
			d.SPA.ServeHTTP(w, req)
			return
		}
		writeError(w, req, http.StatusNotFound, "not_found", "resource not found")
	})
	return r
}

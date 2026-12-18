package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"

	"vaultory/internal/accounts"
	"vaultory/internal/auth"
)

type Deps struct {
	Auth     *auth.Service
	Accounts *accounts.Service
	Version  string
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
				r.Use(requireAuth(d.Auth))
				r.Post("/logout", ah.logout)
				r.Get("/me", ah.me)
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

		// Rute terautentikasi lain didaftarkan di plan berikutnya.
		r.Group(func(r chi.Router) {
			r.Use(requireAuth(d.Auth))
		})
	})

	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		writeError(w, req, http.StatusNotFound, "not_found", "resource not found")
	})
	return r
}

package api

import (
	"context"
	"net/http"
	"time"

	"vaultory/internal/auth"
)

const (
	sessionCookieName = "vaultory_session"
	csrfHeader        = "X-Vaultory-CSRF"
)

type ctxKey struct{}

// requireCSRF: metode non-aman wajib membawa header kustom (tidak bisa dikirim lintas-origin tanpa preflight).
func requireCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if r.Header.Get(csrfHeader) != "1" {
				writeError(w, r, http.StatusForbidden, "csrf", "missing "+csrfHeader+" header")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// requireAuth memvalidasi sesi. Kecuali allowMustChange=true, user yang masih wajib ganti
// password ditolak 403 (dipaksa di server, bukan hanya di UI).
func requireAuth(svc *auth.Service, allowMustChange ...bool) func(http.Handler) http.Handler {
	allow := len(allowMustChange) > 0 && allowMustChange[0]
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := r.Cookie(sessionCookieName)
			if err != nil || c.Value == "" {
				writeError(w, r, http.StatusUnauthorized, "unauthorized", "authentication required")
				return
			}
			u, err := svc.Authenticate(r.Context(), c.Value)
			if err != nil {
				writeError(w, r, http.StatusUnauthorized, "unauthorized", "authentication required")
				return
			}
			if u.MustChangePassword && !allow {
				writeError(w, r, http.StatusForbidden, "password_change_required", "password change required")
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, u)))
		})
	}
}

func userFrom(r *http.Request) auth.User {
	u, _ := r.Context().Value(ctxKey{}).(auth.User)
	return u
}

func isSecure(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, token string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName, Value: token, Path: "/",
		MaxAge: int(ttl.Seconds()), HttpOnly: true, Secure: isSecure(r), SameSite: http.SameSiteStrictMode,
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: isSecure(r), SameSite: http.SameSiteStrictMode,
	})
}

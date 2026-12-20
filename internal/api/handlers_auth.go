package api

import (
	"errors"
	"net"
	"net/http"

	"vaultory/internal/auth"
)

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type authHandlers struct{ svc *auth.Service }

func (h authHandlers) status(w http.ResponseWriter, r *http.Request) {
	need, err := h.svc.NeedsSetup(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"setup_required": need})
}

func (h authHandlers) setup(w http.ResponseWriter, r *http.Request) {
	var in credentials
	if !decodeJSON(w, r, &in) {
		return
	}
	u, tok, err := h.svc.Setup(r.Context(), in.Username, in.Password)
	switch {
	case errors.Is(err, auth.ErrInvalidInput):
		writeError(w, r, http.StatusUnprocessableEntity, "validation",
			"username must be 3-64 characters and password at least 10 characters")
	case errors.Is(err, auth.ErrSetupDone):
		writeError(w, r, http.StatusConflict, "setup_done", "initial setup already completed")
	case err != nil:
		writeError(w, r, http.StatusInternalServerError, "internal", "internal error")
	default:
		setSessionCookie(w, r, tok, h.svc.TTL())
		writeJSON(w, r, http.StatusOK, u)
	}
}

func (h authHandlers) login(w http.ResponseWriter, r *http.Request) {
	var in credentials
	if !decodeJSON(w, r, &in) {
		return
	}
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		ip = r.RemoteAddr
	}
	u, tok, err := h.svc.Login(r.Context(), ip, in.Username, in.Password)
	switch {
	case errors.Is(err, auth.ErrRateLimited):
		writeError(w, r, http.StatusTooManyRequests, "rate_limited", "too many failed attempts, try again later")
	case errors.Is(err, auth.ErrInvalidCredentials):
		writeError(w, r, http.StatusUnauthorized, "invalid_credentials", "invalid username or password")
	case err != nil:
		writeError(w, r, http.StatusInternalServerError, "internal", "internal error")
	default:
		setSessionCookie(w, r, tok, h.svc.TTL())
		writeJSON(w, r, http.StatusOK, u)
	}
}

func (h authHandlers) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookieName); err == nil {
		h.svc.Logout(r.Context(), c.Value)
	}
	clearSessionCookie(w, r)
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true})
}

func (h authHandlers) me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, r, http.StatusOK, userFrom(r))
}

type changePasswordInput struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

func (h authHandlers) changePassword(w http.ResponseWriter, r *http.Request) {
	var in changePasswordInput
	if !decodeJSON(w, r, &in) {
		return
	}
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		writeError(w, r, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		ip = r.RemoteAddr
	}
	err = h.svc.ChangePassword(r.Context(), ip, userFrom(r), c.Value, in.CurrentPassword, in.NewPassword)
	switch {
	case errors.Is(err, auth.ErrInvalidInput):
		writeError(w, r, http.StatusUnprocessableEntity, "validation", "new password must be at least 10 characters")
	case errors.Is(err, auth.ErrWeakPassword):
		writeError(w, r, http.StatusUnprocessableEntity, "weak_password",
			"new password must differ from the current and default password")
	case errors.Is(err, auth.ErrRateLimited):
		writeError(w, r, http.StatusTooManyRequests, "rate_limited", "too many failed attempts, try again later")
	case errors.Is(err, auth.ErrInvalidCredentials):
		writeError(w, r, http.StatusUnprocessableEntity, "invalid_current_password", "current password is incorrect")
	case err != nil:
		writeError(w, r, http.StatusInternalServerError, "internal", "internal error")
	default:
		u := userFrom(r)
		u.MustChangePassword = false
		writeJSON(w, r, http.StatusOK, u)
	}
}

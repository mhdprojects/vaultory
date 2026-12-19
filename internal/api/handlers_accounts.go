package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"

	"vaultory/internal/accounts"
)

type accountHandlers struct {
	svc *accounts.Service
}

// fail memetakan error Service ke HTTP (lihat tabel di awal Task 9). Pesan selalu dari accounts.UserMessage.
func (h accountHandlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	var inUse *accounts.InUseError
	msg := accounts.UserMessage(err)
	switch {
	case errors.Is(err, accounts.ErrSecretsUnreadable):
		writeError(w, r, http.StatusConflict, "secrets_unreadable", msg)
	case errors.As(err, &inUse):
		writeErrorDetails(w, r, http.StatusConflict, "in_use", msg, map[string]any{"jobs": inUse.Jobs})
	case errors.Is(err, accounts.ErrNameTaken):
		writeError(w, r, http.StatusConflict, "name_taken", msg)
	case errors.Is(err, accounts.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "not_found", msg)
	case errors.Is(err, accounts.ErrInvalid):
		writeError(w, r, http.StatusUnprocessableEntity, "validation", msg)
	case errors.Is(err, accounts.ErrBadState):
		writeError(w, r, http.StatusBadRequest, "bad_state", msg)
	case errors.Is(err, accounts.ErrScanFailed):
		writeError(w, r, http.StatusBadGateway, "scan_failed", msg)
	default:
		slog.ErrorContext(r.Context(), "accounts: unexpected error", "err", err)
		writeError(w, r, http.StatusInternalServerError, "internal", "internal error")
	}
}

func (h accountHandlers) list(w http.ResponseWriter, r *http.Request) {
	list, err := h.svc.List(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := make([]accounts.PublicAccount, 0, len(list))
	for _, a := range list {
		out = append(out, a.Public())
	}
	writeJSON(w, r, http.StatusOK, out)
}

func (h accountHandlers) get(w http.ResponseWriter, r *http.Request) {
	a, err := h.svc.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, a.Public())
}

func (h accountHandlers) create(w http.ResponseWriter, r *http.Request) {
	var in accounts.Input
	if !decodeJSON(w, r, &in) {
		return
	}
	a, err := h.svc.Create(r.Context(), in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusCreated, a.Public())
}

func (h accountHandlers) update(w http.ResponseWriter, r *http.Request) {
	var in accounts.Input
	if !decodeJSON(w, r, &in) {
		return
	}
	a, err := h.svc.Update(r.Context(), chi.URLParam(r, "id"), in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, a.Public())
}

func (h accountHandlers) delete(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.Delete(r.Context(), chi.URLParam(r, "id")); err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true})
}

// test menguji akun tersimpan. Service.Test bisa mengembalikan hasil sekaligus error (gagal mencatat
// hasil): hasil tetap dikirim ke klien, error-nya dicatat di log.
func (h accountHandlers) test(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.Test(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		if res == (accounts.TestResult{}) { // tidak ada hasil: akun tidak ada, dsb.
			h.fail(w, r, err)
			return
		}
		slog.ErrorContext(r.Context(), "accounts: record test result failed", "err", err)
	}
	writeJSON(w, r, http.StatusOK, res)
}

// testInputReq: konfigurasi belum tersimpan; account_id opsional (bila diisi, rahasia kosong
// memakai rahasia tersimpan akun itu, mis. saat mengedit akun).
type testInputReq struct {
	AccountID string `json:"account_id"`
	accounts.Input
}

func (h accountHandlers) testInput(w http.ResponseWriter, r *http.Request) {
	var in testInputReq
	if !decodeJSON(w, r, &in) {
		return
	}
	writeJSON(w, r, http.StatusOK, h.svc.TestInput(r.Context(), in.AccountID, in.Input))
}

type hostKeyReq struct {
	Host string `json:"host"`
	Port int    `json:"port"`
}

func (h accountHandlers) sftpHostKey(w http.ResponseWriter, r *http.Request) {
	var in hostKeyReq
	if !decodeJSON(w, r, &in) {
		return
	}
	fp, err := h.svc.ScanSFTPHostKey(r.Context(), in.Host, in.Port) // ErrInvalid->422, ErrScanFailed->502
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"fingerprint": fp})
}

// gdriveRedirectURI menampilkan redirect URI tetap dari konfigurasi agar bisa didaftarkan di Google Cloud Console.
func (h accountHandlers) gdriveRedirectURI(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, r, http.StatusOK, map[string]any{"redirect_uri": h.svc.GDriveRedirectURL()})
}

// gdriveAuthorize: redirect URI tetap dari konfigurasi (Service dibuat dengan config.OAuthRedirectURL()).
func (h accountHandlers) gdriveAuthorize(w http.ResponseWriter, r *http.Request) {
	u, err := h.svc.GDriveAuthURL(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"url": u})
}

// callbackMessage memetakan error ke pesan TETAP per kelas error; err.Error() dan parameter `error`
// dari Google tidak pernah diteruskan ke URL redirect.
func callbackMessage(err error) string {
	switch {
	case errors.Is(err, accounts.ErrBadState):
		return "invalid or expired authorization state"
	case errors.Is(err, accounts.ErrNotFound):
		return "storage account no longer exists"
	case errors.Is(err, accounts.ErrSecretsUnreadable):
		return "stored credentials cannot be decrypted; re-enter them"
	case errors.Is(err, accounts.ErrInvalid):
		return "invalid authorization request"
	case errors.Is(err, accounts.ErrExchangeFailed):
		return "google token exchange failed"
	default:
		return "authorization failed"
	}
}

// gdriveCallback dipanggil oleh redirect Google (navigasi lintas-situs, cookie sesi SameSite=Strict tidak ikut),
// sehingga keamanannya bertumpu pada state acak sekali-pakai.
func (h accountHandlers) gdriveCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	back := func(ok bool, msg string) {
		v := url.Values{}
		if ok {
			v.Set("gdrive", "ok")
		} else {
			v.Set("gdrive", "error")
			v.Set("message", msg)
		}
		http.Redirect(w, r, "/?"+v.Encode()+"#/storage-accounts", http.StatusFound)
	}
	if q.Get("error") != "" { // user menolak / Google menolak; teks dari query tidak dipantulkan
		back(false, "authorization was denied or failed")
		return
	}
	if _, err := h.svc.GDriveCallback(context.WithoutCancel(r.Context()), q.Get("state"), q.Get("code")); err != nil {
		if callbackMessage(err) == "authorization failed" {
			slog.ErrorContext(r.Context(), "gdrive callback failed", "err", err)
		}
		back(false, callbackMessage(err))
		return
	}
	back(true, "")
}

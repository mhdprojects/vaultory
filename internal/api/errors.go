package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"vaultory/internal/connections"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
)

// statusClientClosedRequest (499, konvensi nginx): klien memutus request sebelum selesai.
const statusClientClosedRequest = 499

// mapStoreError menerjemahkan error domain ke respons HTTP. Error tak dikenal → 500 tanpa membocorkan detail.
func mapStoreError(w http.ResponseWriter, r *http.Request, err error) {
	var jv *jobs.ValidationError
	var inUse *connections.InUseError
	var jobInUse *jobs.InUseError
	switch {
	case r.Context().Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		// Klien sudah pergi: bukan error server, jangan dicatat sebagai "unexpected". Respons kemungkinan tak terbaca.
		slog.DebugContext(r.Context(), "api: request cancelled", "path", r.URL.Path, "err", err)
		writeError(w, r, statusClientClosedRequest, "cancelled", "request cancelled")
	case errors.Is(err, connections.ErrInvalid): // termasuk *connections.ValidationError
		// 422 konsisten dengan API akun (Plan 3); pesan bersih lewat UserMessage (tanpa prefix paket).
		writeError(w, r, http.StatusUnprocessableEntity, "validation", connections.UserMessage(err))
	case errors.As(err, &jv):
		writeError(w, r, http.StatusUnprocessableEntity, "validation", jv.Msg)
	case errors.Is(err, connections.ErrSecretsUnreadable):
		// password tersimpan tak bisa didekripsi (kunci salah / data korup); perbaiki dengan PUT berisi password baru
		writeError(w, r, http.StatusConflict, "secrets_unreadable", connections.UserMessage(err))
	case errors.As(err, &inUse):
		// InUseError tanpa job (diblokir FK lain) harus tampil sebagai [] bukan null
		jobNames := inUse.Jobs
		if jobNames == nil {
			jobNames = []string{}
		}
		writeErrorDetails(w, r, http.StatusConflict, "in_use", connections.UserMessage(err), map[string]any{"jobs": jobNames})
	case errors.As(err, &jobInUse):
		writeError(w, r, http.StatusConflict, "in_use", jobs.UserMessage(err))
	case errors.Is(err, connections.ErrNotFound), errors.Is(err, jobs.ErrNotFound), errors.Is(err, executions.ErrNotFound), errors.Is(err, executions.ErrJobNotFound):
		writeError(w, r, http.StatusNotFound, "not_found", "resource not found")
	case errors.Is(err, connections.ErrNameTaken), errors.Is(err, jobs.ErrNameTaken):
		writeError(w, r, http.StatusConflict, "name_taken", "name already in use")
	case errors.Is(err, jobs.ErrBusy):
		writeError(w, r, http.StatusConflict, "busy", "job has queued or running executions")
	case errors.Is(err, executions.ErrInvalidInput):
		writeError(w, r, http.StatusUnprocessableEntity, "validation", "invalid request parameter")
	case errors.Is(err, executions.ErrOverlap):
		writeError(w, r, http.StatusConflict, "overlap", "job already has a queued or running execution")
	case errors.Is(err, executions.ErrNoArtifact):
		writeError(w, r, http.StatusConflict, "no_artifact", "no staged artifact is available; run the job again")
	case errors.Is(err, executions.ErrInvalidTransition), errors.Is(err, executions.ErrNotCancellable):
		writeError(w, r, http.StatusConflict, "invalid_state", "operation not allowed in the current state")
	default:
		// Detail hanya ke log server (error store tidak memuat password), klien menerima pesan generik.
		slog.ErrorContext(r.Context(), "api: unexpected error", "path", r.URL.Path, "err", err)
		writeError(w, r, http.StatusInternalServerError, "internal", "internal error")
	}
}

package api

import (
	"context"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"strconv"

	"github.com/go-chi/chi/v5"

	"vaultory/internal/accounts"
	"vaultory/internal/domain"
	"vaultory/internal/events"
	"vaultory/internal/executions"
	"vaultory/internal/storage"
)

// executionHandlers: Execution/Artifact/Destination tidak memuat rahasia; StagingPath disembunyikan (json:"-"),
// sehingga path di disk server tidak pernah terkirim ke klien.
type executionHandlers struct {
	execs     *executions.Store
	pool      WorkPool
	hub       *events.Hub    // opsional; nil → tidak ada event
	providers providerSource // untuk download; nil → rute download tidak dipasang
}

// providerSource membangun provider penyimpanan dari id akun (dipenuhi *accounts.Service).
type providerSource interface {
	Provider(ctx context.Context, id string) (storage.Provider, error)
}

// objectOpener dipenuhi provider yang bisa membuka objek sebagai file lokal (saat ini hanya Local).
type objectOpener interface {
	Open(ctx context.Context, key string) (*os.File, error)
}

// download mengalirkan artifact dari destinasi Local yang sukses. Klien tidak pernah mengirim path: server
// membaca object_key dari database dan membukanya lewat provider akun (yang menolak key di luar base path).
func (h executionHandlers) download(w http.ResponseWriter, r *http.Request) {
	id, destID := chi.URLParam(r, "id"), chi.URLParam(r, "destID")
	if _, err := h.execs.Get(r.Context(), id); err != nil {
		mapStoreError(w, r, err)
		return
	}
	dests, err := h.execs.Destinations(r.Context(), id)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	var dest *executions.Destination
	for i := range dests {
		if dests[i].ID == destID {
			dest = &dests[i]
			break
		}
	}
	if dest == nil {
		writeError(w, r, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	if dest.Provider != string(accounts.ProviderLocal) || dest.Status != domain.DestSucceeded || dest.DeletedAt != nil {
		writeError(w, r, http.StatusConflict, "not_downloadable", "this destination cannot be downloaded")
		return
	}
	prov, err := h.providers.Provider(r.Context(), dest.AccountID)
	if errors.Is(err, accounts.ErrNotFound) {
		writeError(w, r, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "api: download provider", "execution_id", id, "err", err)
		writeError(w, r, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	op, ok := prov.(objectOpener)
	if !ok {
		writeError(w, r, http.StatusConflict, "not_downloadable", "this destination cannot be downloaded")
		return
	}
	f, err := op.Open(r.Context(), dest.ObjectKey)
	if errors.Is(err, storage.ErrNotFound) {
		writeError(w, r, http.StatusNotFound, "not_found", "backup file no longer exists on disk")
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "api: download open", "execution_id", id, "err", err)
		writeError(w, r, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	name := path.Base(dest.ObjectKey)
	if art, err := h.execs.ArtifactFor(r.Context(), id); err == nil && art != nil && art.FileName != "" {
		name = art.FileName
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, name, st.ModTime(), f)
}

// publishUpdated mengirim "execution.updated" dengan bentuk payload yang sama seperti worker (Runner.emitExec),
// untuk perubahan status yang terjadi di handler (bukan di worker): queued→cancelled dan retry-upload→queued.
func (h executionHandlers) publishUpdated(e executions.Execution) {
	if h.hub == nil {
		return
	}
	h.hub.Publish(events.Event{Type: "execution.updated", Data: map[string]any{
		"id": e.ID, "job_id": e.JobID, "status": e.Status, "stage": e.Stage}})
}

// queryInt membaca parameter bilangan bulat opsional. Kosong → 0 (store memakai default); bukan angka → 422.
func queryInt(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "validation", "invalid "+name+" parameter")
		return 0, false
	}
	return n, true
}

// queryLimit: limit di luar rentang dinormalkan oleh store (<=0 → default, > maks → maks).
func queryLimit(w http.ResponseWriter, r *http.Request) (int, bool) {
	n, ok := queryInt(w, r, "limit")
	if !ok {
		return 0, false
	}
	// Jepit sebelum konversi ke int (aman di platform 32-bit); store tetap memotong ke maksimumnya sendiri.
	return int(max(min(n, 1<<20), 0)), true
}

func (h executionHandlers) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := executions.Filter{JobID: q.Get("job_id"), Status: domain.Status(q.Get("status")), BeforeID: q.Get("before")}
	if f.Status != "" && !f.Status.Valid() {
		// 422 "validation" mengikuti konvensi bersama (store juga mengembalikan ErrInvalidInput → 422).
		writeError(w, r, http.StatusUnprocessableEntity, "validation", "unknown status filter")
		return
	}
	var ok bool
	if f.Limit, ok = queryLimit(w, r); !ok {
		return
	}
	list, err := h.execs.List(r.Context(), f)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	if list == nil {
		list = []executions.Execution{}
	}
	writeJSON(w, r, http.StatusOK, list)
}

type executionDetail struct {
	executions.Execution
	Artifact     *executions.Artifact     `json:"artifact"`
	Destinations []executions.Destination `json:"destinations"`
}

func (h executionHandlers) get(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	e, err := h.execs.Get(r.Context(), id)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	art, err := h.execs.ArtifactFor(r.Context(), id)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	dests, err := h.execs.Destinations(r.Context(), id)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	if dests == nil {
		dests = []executions.Destination{}
	}
	writeJSON(w, r, http.StatusOK, executionDetail{Execution: e, Artifact: art, Destinations: dests})
}

func (h executionHandlers) logs(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	// Store.Logs mengembalikan daftar kosong untuk id tak dikenal; cek keberadaan agar menjadi 404.
	if _, err := h.execs.Get(r.Context(), id); err != nil {
		mapStoreError(w, r, err)
		return
	}
	after, ok := queryInt(w, r, "after")
	if !ok {
		return
	}
	limit, ok := queryLimit(w, r)
	if !ok {
		return
	}
	logs, err := h.execs.Logs(r.Context(), id, after, limit)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	if logs == nil {
		logs = []executions.LogEntry{}
	}
	writeJSON(w, r, http.StatusOK, logs)
}

type cancelResult struct {
	CancelRequested bool          `json:"cancel_requested"`
	Status          domain.Status `json:"status,omitempty"`
}

// cancel meminta pembatalan lewat pool. Pool.Cancel yang sukses TIDAK menjamin eksekusi berakhir "cancelled":
// eksekusi queued langsung menjadi cancelled, tetapi eksekusi running hanya menerima pembatalan context dan bisa
// tetap berakhir succeeded/partial/failed/interrupted (mis. upload sudah selesai saat sinyal tiba). Karena itu
// respons melaporkan "cancel_requested" plus status terkini hasil baca ulang. Bila pembatalan langsung berlaku
// (queued → cancelled) handler mengirim event "execution.updated"; untuk eksekusi running, status akhirnya dikirim
// worker lewat SSE saat eksekusi berakhir (klien yang tidak terhubung ke SSE perlu membaca ulang detailnya).
func (h executionHandlers) cancel(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	// Pool mengembalikan ErrNotCancellable juga untuk id tak dikenal; cek dulu agar id tak dikenal → 404.
	if _, err := h.execs.Get(r.Context(), id); err != nil {
		mapStoreError(w, r, err)
		return
	}
	if err := h.pool.Cancel(r.Context(), id); err != nil {
		mapStoreError(w, r, err)
		return
	}
	res := cancelResult{CancelRequested: true}
	e, err := h.execs.Get(r.Context(), id)
	if err != nil {
		// Pembatalan sudah terkirim; gagal baca ulang tidak membatalkannya. Catat, lalu kirim tanpa status.
		slog.WarnContext(r.Context(), "api: re-read after cancel failed", "execution_id", id, "err", err)
	} else {
		res.Status = e.Status
		if e.Status == domain.StatusCancelled {
			// Eksekusi queued dibatalkan langsung oleh pool tanpa melewati worker: worker tidak akan mengirim event.
			h.publishUpdated(e)
		}
	}
	writeJSON(w, r, http.StatusOK, res)
}

// retryUpload mengantrekan ulang eksekusi yang sama; worker melanjutkan dari artifact di staging (tanpa dump ulang).
func (h executionHandlers) retryUpload(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := h.execs.Requeue(r.Context(), id); err != nil {
		mapStoreError(w, r, err)
		return
	}
	h.pool.Wake()
	e, err := h.execs.Get(r.Context(), id)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	h.publishUpdated(e)
	writeJSON(w, r, http.StatusAccepted, e)
}

// artifacts hanya mendaftar metadata dari database; tidak ada path klien yang dipakai untuk mengakses berkas.
func (h executionHandlers) artifacts(w http.ResponseWriter, r *http.Request) {
	limit, ok := queryLimit(w, r)
	if !ok {
		return
	}
	items, err := h.execs.ListArtifacts(r.Context(), r.URL.Query().Get("job_id"), limit)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	if items == nil {
		items = []executions.ArtifactItem{}
	}
	writeJSON(w, r, http.StatusOK, items)
}

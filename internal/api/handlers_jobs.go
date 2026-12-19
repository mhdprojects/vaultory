package api

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"vaultory/internal/domain"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
	"vaultory/internal/retention"
)

// jobHandlers: Job tidak memuat rahasia (koneksi/akun hanya dirujuk lewat ID), sehingga aman diserialisasi langsung.
type jobHandlers struct {
	jobs  *jobs.Store
	execs *executions.Store
	ret   *retention.Service
	pool  WorkPool
}

func (h jobHandlers) list(w http.ResponseWriter, r *http.Request) {
	list, err := h.jobs.List(r.Context())
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	if list == nil {
		list = []jobs.Job{}
	}
	writeJSON(w, r, http.StatusOK, list)
}

func (h jobHandlers) get(w http.ResponseWriter, r *http.Request) {
	j, err := h.jobs.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, j)
}

func (h jobHandlers) create(w http.ResponseWriter, r *http.Request) {
	var in jobs.Input
	if !decodeJSON(w, r, &in) {
		return
	}
	j, err := h.jobs.Create(r.Context(), in)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusCreated, j)
}

func (h jobHandlers) update(w http.ResponseWriter, r *http.Request) {
	var in jobs.Input
	if !decodeJSON(w, r, &in) {
		return
	}
	j, err := h.jobs.Update(r.Context(), chi.URLParam(r, "id"), in)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, j)
}

func (h jobHandlers) delete(w http.ResponseWriter, r *http.Request) {
	if err := h.jobs.Delete(r.Context(), chi.URLParam(r, "id")); err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]bool{"deleted": true})
}

// run hanya meng-enqueue; pekerjaan sebenarnya dijalankan pool.
func (h jobHandlers) run(w http.ResponseWriter, r *http.Request) {
	j, err := h.jobs.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	e, err := h.execs.Enqueue(r.Context(), j.ID, domain.TriggerManual, j.AllowOverlap)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	h.pool.Wake()
	writeJSON(w, r, http.StatusAccepted, e)
}

// retentionPreview adalah dry-run: tidak menghapus apa pun.
func (h jobHandlers) retentionPreview(w http.ResponseWriter, r *http.Request) {
	c, err := h.ret.Preview(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	if c == nil {
		c = []retention.Candidate{}
	}
	writeJSON(w, r, http.StatusOK, c)
}

// retentionApply menghapus objek remote sesuai kebijakan retensi job (destruktif; terautentikasi + CSRF).
func (h jobHandlers) retentionApply(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	// Pastikan job ada sebelum Apply: Apply membuat kunci per-id, jadi id sembarang tidak boleh sampai ke sana.
	if _, err := h.jobs.Get(r.Context(), id); err != nil {
		mapStoreError(w, r, err)
		return
	}
	res, err := h.ret.Apply(r.Context(), id)
	if err != nil {
		if res.Deleted > 0 {
			// Apply terputus di tengah jalan: sebagian objek sudah terhapus (tercatat juga di log eksekusi).
			slog.InfoContext(r.Context(), "api: retention apply interrupted", "job_id", id, "deleted", res.Deleted)
		}
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, res)
}

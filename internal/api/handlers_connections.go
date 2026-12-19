package api

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"vaultory/internal/connections"
	"vaultory/internal/health"
)

type connectionHandlers struct {
	conns  *connections.Store
	health *health.Service
}

// connectionView menyertakan connections.Public (termasuk password_set dan password_unreadable;
// password_unreadable true = password tersimpan tak bisa didekripsi, UI harus meminta input ulang
// lewat PUT). Password tidak pernah diserialisasi.
type connectionView struct {
	connections.Public
	Health *health.Record `json:"health"`
}

func (h connectionHandlers) view(r *http.Request, c connections.Connection) (connectionView, error) {
	rec, err := h.health.Latest(r.Context(), c.ID)
	return connectionView{Public: c.Public(), Health: rec}, err
}

func (h connectionHandlers) list(w http.ResponseWriter, r *http.Request) {
	all, err := h.conns.List(r.Context())
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	out := make([]connectionView, 0, len(all))
	for _, c := range all {
		v, err := h.view(r, c)
		if err != nil {
			mapStoreError(w, r, err)
			return
		}
		out = append(out, v)
	}
	writeJSON(w, r, http.StatusOK, out)
}

func (h connectionHandlers) get(w http.ResponseWriter, r *http.Request) {
	// GetTolerant: hanya data tampilan yang dibutuhkan, sehingga koneksi dengan password rusak tetap bisa dilihat/diedit.
	c, err := h.conns.GetTolerant(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	v, err := h.view(r, c)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, v)
}

func (h connectionHandlers) create(w http.ResponseWriter, r *http.Request) {
	var in connections.Input
	if !decodeJSON(w, r, &in) {
		return
	}
	c, err := h.conns.Create(r.Context(), in)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	// pengecekan awal agar status langsung terlihat; kegagalan bukan error pembuatan
	h.health.CheckNow(r.Context(), c.ID, c.Target())
	v, _ := h.view(r, c)
	writeJSON(w, r, http.StatusCreated, v)
}

// duplicate menyalin koneksi (termasuk password, di server) dengan nama dan database baru.
func (h connectionHandlers) duplicate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name     string `json:"name"`
		Database string `json:"database_name"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	c, err := h.conns.Duplicate(r.Context(), chi.URLParam(r, "id"), in.Name, in.Database)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	h.health.CheckNow(r.Context(), c.ID, c.Target())
	v, _ := h.view(r, c)
	writeJSON(w, r, http.StatusCreated, v)
}

func (h connectionHandlers) update(w http.ResponseWriter, r *http.Request) {
	var in connections.Input
	if !decodeJSON(w, r, &in) {
		return
	}
	c, err := h.conns.Update(r.Context(), chi.URLParam(r, "id"), in)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	v, _ := h.view(r, c)
	writeJSON(w, r, http.StatusOK, v)
}

func (h connectionHandlers) delete(w http.ResponseWriter, r *http.Request) {
	if err := h.conns.Delete(r.Context(), chi.URLParam(r, "id")); err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]bool{"deleted": true})
}

// testInput memeriksa kredensial yang belum disimpan; hasilnya tidak dipersist.
func (h connectionHandlers) testInput(w http.ResponseWriter, r *http.Request) {
	var in connections.Input
	if !decodeJSON(w, r, &in) {
		return
	}
	in, err := connections.Normalize(in, true)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, h.health.CheckTarget(r.Context(), connections.TargetFromInput(in)))
}

func (h connectionHandlers) checkNow(w http.ResponseWriter, r *http.Request) {
	// Get ketat: butuh password terdekripsi; bila tak terbaca -> mapStoreError memberi 409 secrets_unreadable.
	c, err := h.conns.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, h.health.CheckNow(r.Context(), c.ID, c.Target()))
}

func (h connectionHandlers) history(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	// GetTolerant: hanya memastikan koneksi ada (404 bila tidak); riwayat tak butuh password.
	if _, err := h.conns.GetTolerant(r.Context(), id); err != nil {
		mapStoreError(w, r, err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	recs, err := h.health.History(r.Context(), id, limit)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	if recs == nil {
		recs = []health.Record{}
	}
	writeJSON(w, r, http.StatusOK, recs)
}

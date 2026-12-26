package api

import (
	"errors"
	"fmt"
	"net/http"

	"vaultory/internal/settings"
)

// settingsHandlers melayani pengaturan aplikasi yang bisa diubah dari UI tanpa restart.
type settingsHandlers struct {
	store *settings.Store
	// stagingDefault: retensi staging dari config; dipakai selama belum pernah diubah lewat UI.
	stagingDefault int
}

type settingsView struct {
	StagingRetentionDays        int `json:"staging_retention_days"`
	StagingRetentionDaysDefault int `json:"staging_retention_days_default"`
	StagingRetentionDaysMin     int `json:"staging_retention_days_min"`
	StagingRetentionDaysMax     int `json:"staging_retention_days_max"`
}

func (h settingsHandlers) view(r *http.Request) (settingsView, error) {
	days, err := h.store.StagingRetentionDays(r.Context(), h.stagingDefault)
	if err != nil && !errors.Is(err, settings.ErrInvalidValue) {
		return settingsView{}, err
	}
	// nilai korup (ErrInvalidValue): days sudah berisi default; tampilkan default agar bisa diperbaiki dari UI
	return settingsView{
		StagingRetentionDays:        days,
		StagingRetentionDaysDefault: h.stagingDefault,
		StagingRetentionDaysMin:     settings.MinStagingRetentionDays,
		StagingRetentionDaysMax:     settings.MaxStagingRetentionDays,
	}, nil
}

func (h settingsHandlers) get(w http.ResponseWriter, r *http.Request) {
	v, err := h.view(r)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, v)
}

func (h settingsHandlers) update(w http.ResponseWriter, r *http.Request) {
	var in struct {
		StagingRetentionDays *int `json:"staging_retention_days"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.StagingRetentionDays == nil {
		writeError(w, r, http.StatusUnprocessableEntity, "validation", "staging_retention_days is required")
		return
	}
	if err := h.store.SetStagingRetentionDays(r.Context(), *in.StagingRetentionDays); err != nil {
		if errors.Is(err, settings.ErrInvalidValue) {
			writeError(w, r, http.StatusUnprocessableEntity, "validation", fmt.Sprintf(
				"staging_retention_days must be a whole number between %d and %d",
				settings.MinStagingRetentionDays, settings.MaxStagingRetentionDays))
			return
		}
		mapStoreError(w, r, err)
		return
	}
	h.get(w, r)
}

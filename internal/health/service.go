package health

import (
	"context"
	"time"

	"vaultory/internal/domain"
)

type CheckFunc func(ctx context.Context, t domain.DBTarget) domain.HealthResult

// ChangeFunc dipanggil saat status sebuah koneksi berubah (atau pengecekan pertama).
type ChangeFunc func(connectionID string, res domain.HealthResult)

// Service menggabungkan pengecekan, penyimpanan riwayat, dan notifikasi perubahan status.
type Service struct {
	check    CheckFunc
	store    *Store
	onChange ChangeFunc
}

func NewService(check CheckFunc, store *Store, onChange ChangeFunc) *Service {
	return &Service{check: check, store: store, onChange: onChange}
}

const checkTimeout = 25 * time.Second

// CheckNow memeriksa koneksi tersimpan, menyimpan hasilnya, dan memicu onChange bila status berubah.
func (s *Service) CheckNow(ctx context.Context, connectionID string, t domain.DBTarget) domain.HealthResult {
	cctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	res := s.check(cctx, t)
	changed, err := s.store.Save(context.WithoutCancel(ctx), connectionID, res)
	if err == nil && changed && s.onChange != nil {
		s.onChange(connectionID, res)
	}
	return res
}

// CheckTarget memeriksa target yang belum disimpan; hasilnya tidak dipersist.
func (s *Service) CheckTarget(ctx context.Context, t domain.DBTarget) domain.HealthResult {
	cctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	return s.check(cctx, t)
}

func (s *Service) Latest(ctx context.Context, connectionID string) (*Record, error) {
	return s.store.Latest(ctx, connectionID)
}

func (s *Service) History(ctx context.Context, connectionID string, limit int) ([]Record, error) {
	return s.store.History(ctx, connectionID, limit)
}

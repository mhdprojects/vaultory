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
	if ctx.Err() != nil {
		// Dibatalkan pemanggil (shutdown / request batal): hasilnya bukan kondisi database yang
		// sebenarnya, jadi jangan dicatat ke riwayat dan jangan memicu onChange.
		return res
	}
	s.record(ctx, connectionID, res)
	return res
}

// record menyimpan hasil (dengan konteks bebas-batal) dan memicu onChange bila status berubah.
func (s *Service) record(ctx context.Context, connectionID string, res domain.HealthResult) {
	changed, err := s.store.Save(context.WithoutCancel(ctx), connectionID, res)
	if err == nil && changed && s.onChange != nil {
		s.onChange(connectionID, res)
	}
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

package health

import (
	"context"

	"vaultory/internal/domain"
)

// StatusSource memenuhi dashboard.HealthSource: status terbaru tiap koneksi yang dipantau
// ("" bila belum pernah dicek). Conns berupa Source (bukan *connections.Store) karena connections
// mengimpor health; *connections.Store memenuhi Source lewat ListMonitored.
type StatusSource struct {
	Store *Store
	Conns Source
}

func (s StatusSource) Statuses(ctx context.Context) ([]domain.HealthStatus, error) {
	list, err := s.Conns.ListMonitored(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]domain.HealthStatus, 0, len(list))
	for _, c := range list {
		rec, err := s.Store.Latest(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		if rec == nil {
			out = append(out, "")
		} else {
			out = append(out, rec.Status)
		}
	}
	return out, nil
}

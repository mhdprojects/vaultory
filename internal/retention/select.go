// Package retention menentukan dan menghapus artifact lama per destinasi.
package retention

import (
	"sort"
	"time"
)

type Policy struct {
	KeepLast *int
	KeepDays *int
}

// Nilai negatif dianggap tidak diset (konservatif; validasi sebenarnya ada di paket jobs).
func (p Policy) keepLast() (int, bool) {
	if p.KeepLast == nil || *p.KeepLast < 0 {
		return 0, false
	}
	return *p.KeepLast, true
}

func (p Policy) keepDays() (int, bool) {
	if p.KeepDays == nil || *p.KeepDays < 0 {
		return 0, false
	}
	return *p.KeepDays, true
}

func (p Policy) Active() bool {
	_, a := p.keepLast()
	_, b := p.keepDays()
	return a || b
}

type Item struct {
	ID      string
	Created time.Time
}

// Select mengembalikan item yang harus dihapus untuk SATU job pada SATU destinasi.
// Item dihapus bila melanggar salah satu kebijakan yang diset. Item terbaru selalu dilindungi sehingga
// destinasi tidak pernah kehilangan salinan sukses terakhirnya. Urutan deterministik: terbaru dulu, seri
// waktu dipecah dengan ID menurun. Item dengan waktu nol (tidak diketahui) tidak pernah dipilih.
func Select(items []Item, p Policy, now time.Time) []Item {
	if !p.Active() || len(items) == 0 {
		return nil
	}
	sorted := append([]Item(nil), items...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if !sorted[i].Created.Equal(sorted[j].Created) {
			return sorted[i].Created.After(sorted[j].Created)
		}
		return sorted[i].ID > sorted[j].ID
	})
	last, hasLast := p.keepLast()
	days, hasDays := p.keepDays()
	var out []Item
	for i, it := range sorted {
		if i == 0 || it.Created.IsZero() {
			continue
		}
		if hasLast && i >= last {
			out = append(out, it)
			continue
		}
		if hasDays && it.Created.Before(now.AddDate(0, 0, -days)) {
			out = append(out, it)
		}
	}
	return out
}

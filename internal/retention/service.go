package retention

import (
	"context"
	"errors"
	"fmt"
	"time"

	"vaultory/internal/accounts"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
	"vaultory/internal/storage"
)

// maxDeletesPerRun membatasi pekerjaan satu Apply; sisanya diproses pada putaran berikutnya.
const maxDeletesPerRun = 500

type Candidate struct {
	DestID      string    `json:"destination_id"`
	ExecutionID string    `json:"execution_id"`
	AccountID   string    `json:"account_id"`
	AccountName string    `json:"account_name"`
	ObjectKey   string    `json:"object_key"`
	Created     time.Time `json:"created_at"`
}

type Result struct {
	Deleted int      `json:"deleted"`
	Errors  []string `json:"errors"`
}

type Service struct {
	exec     *executions.Store
	jobs     *jobs.Store
	accounts *accounts.Store
	factory  accounts.ProviderFactory
	now      func() time.Time
}

func NewService(exec *executions.Store, jobsStore *jobs.Store, acc *accounts.Store, factory accounts.ProviderFactory) *Service {
	return &Service{exec: exec, jobs: jobsStore, accounts: acc, factory: factory, now: time.Now}
}

func (s *Service) SetClock(f func() time.Time) { s.now = f }

func policyOf(j jobs.Job) Policy {
	return Policy{KeepLast: j.RetentionKeepLast, KeepDays: j.RetentionKeepDays}
}

// candidates mengelompokkan objek sukses per akun, lalu menerapkan kebijakan per kelompok.
func (s *Service) candidates(ctx context.Context, j jobs.Job) ([]Candidate, error) {
	p := policyOf(j)
	if !p.Active() {
		return nil, nil
	}
	objs, err := s.exec.SuccessfulObjects(ctx, j.ID)
	if err != nil {
		return nil, err
	}
	byAccount := map[string][]executions.ObjectRef{}
	var order []string
	for _, o := range objs {
		if _, ok := byAccount[o.AccountID]; !ok {
			order = append(order, o.AccountID)
		}
		byAccount[o.AccountID] = append(byAccount[o.AccountID], o)
	}
	var out []Candidate
	for _, accID := range order {
		group := byAccount[accID]
		items := make([]Item, len(group))
		byID := map[string]executions.ObjectRef{}
		for i, o := range group {
			items[i] = Item{ID: o.DestID, Created: o.Created}
			byID[o.DestID] = o
		}
		name := accID
		if a, err := s.accounts.Get(ctx, accID); err == nil {
			name = a.Name
		}
		for _, it := range Select(items, p, s.now()) {
			o := byID[it.ID]
			out = append(out, Candidate{DestID: o.DestID, ExecutionID: o.ExecutionID, AccountID: accID, AccountName: name,
				ObjectKey: o.ObjectKey, Created: o.Created})
		}
	}
	return out, nil
}

// Preview (dry-run) mengembalikan objek yang akan dihapus tanpa menghapus apa pun.
func (s *Service) Preview(ctx context.Context, jobID string) ([]Candidate, error) {
	j, err := s.jobs.Get(ctx, jobID)
	if err != nil {
		return nil, err
	}
	return s.candidates(ctx, j)
}

// Apply menghapus kandidat (maks maxDeletesPerRun per panggilan). Kegagalan satu objek dicatat dan tidak
// menghentikan yang lain. Pembatalan ctx menghentikan proses dan mengembalikan hasil sebagian beserta ctx.Err().
func (s *Service) Apply(ctx context.Context, jobID string) (Result, error) {
	j, err := s.jobs.Get(ctx, jobID)
	if err != nil {
		return Result{}, err
	}
	cands, err := s.candidates(ctx, j)
	if err != nil {
		return Result{}, err
	}
	if len(cands) > maxDeletesPerRun {
		cands = cands[:maxDeletesPerRun]
	}
	res := Result{Errors: []string{}}
	provs := map[string]storage.Provider{}
	failedAcc := map[string]bool{}
	for _, c := range cands {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if failedAcc[c.AccountID] {
			continue
		}
		prov, ok := provs[c.AccountID]
		if !ok {
			prov, err = s.provider(ctx, c.AccountID)
			if err != nil {
				failedAcc[c.AccountID] = true
				msg := fmt.Sprintf("account %s unavailable, nothing deleted there: %v", c.AccountName, err)
				res.Errors = append(res.Errors, msg)
				s.exec.AddLog(ctx, c.ExecutionID, "warn", "retention", "retention skipped: "+msg)
				continue
			}
			provs[c.AccountID] = prov
		}
		if err := s.deleteOne(ctx, prov, c); err != nil {
			msg := fmt.Sprintf("%s on %s: %v", c.ObjectKey, c.AccountName, err)
			res.Errors = append(res.Errors, msg)
			s.exec.AddLog(ctx, c.ExecutionID, "warn", "retention", "retention failed to delete "+msg)
			continue
		}
		res.Deleted++
		s.exec.AddLog(ctx, c.ExecutionID, "info", "retention", fmt.Sprintf("retention deleted %s from %s", c.ObjectKey, c.AccountName))
	}
	return res, nil
}

func (s *Service) provider(ctx context.Context, accountID string) (storage.Provider, error) {
	acc, err := s.accounts.Get(ctx, accountID)
	if err != nil {
		return nil, err
	}
	prov, err := s.factory.Build(ctx, acc)
	if err != nil {
		return nil, err
	}
	if prov == nil {
		return nil, errors.New("no provider")
	}
	return prov, nil
}

// deleteOne menghapus objek jauh lebih dulu, baru menandai deleted_at. Key dari DB divalidasi CleanKey
// (relatif, tanpa "..", tanpa karakter kontrol) sehingga tidak bisa keluar dari akar akun.
func (s *Service) deleteOne(ctx context.Context, prov storage.Provider, c Candidate) error {
	key, err := storage.CleanKey(c.ObjectKey)
	if err != nil {
		return err
	}
	if err := prov.Delete(ctx, key); err != nil && !errors.Is(err, storage.ErrNotFound) {
		return err
	}
	return s.exec.MarkDestDeleted(ctx, c.DestID)
}

// Sweep menerapkan retention pada semua job yang punya kebijakan; mengembalikan total objek terhapus.
// Kegagalan satu job tidak menghentikan job lain; error digabung. Pembatalan ctx menghentikan sweep.
func (s *Service) Sweep(ctx context.Context) (int, error) {
	all, err := s.jobs.List(ctx)
	if err != nil {
		return 0, err
	}
	total := 0
	var errs []error
	for _, j := range all {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		if !policyOf(j).Active() {
			continue
		}
		res, err := s.Apply(ctx, j.ID)
		total += res.Deleted
		if err != nil {
			errs = append(errs, fmt.Errorf("job %s: %w", j.ID, err))
			if ctx.Err() != nil {
				break
			}
		}
	}
	return total, errors.Join(errs...)
}

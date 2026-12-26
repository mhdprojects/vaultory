package retention

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"vaultory/internal/accounts"
	"vaultory/internal/domain"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
	"vaultory/internal/storage"
)

// maxDeletesPerRun membatasi pekerjaan satu Apply; sisanya diproses pada putaran berikutnya.
const maxDeletesPerRun = 500

// defaultDeleteTimeout membatasi satu panggilan Provider.Delete agar provider yang menggantung tidak
// menahan Apply (dan kunci per-job) tanpa batas.
const defaultDeleteTimeout = 60 * time.Second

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

// Plan adalah hasil pratinjau lengkap. Candidates berurutan terlama dulu (urutan yang sama dengan Apply);
// Apply hanya memproses Limit pertama, sisanya pada putaran berikutnya (Truncated = Total > Limit).
type Plan struct {
	Candidates []Candidate `json:"candidates"`
	Total      int         `json:"total"`
	Limit      int         `json:"limit"`
	Truncated  bool        `json:"truncated"`
}

type Service struct {
	exec          *executions.Store
	jobs          *jobs.Store
	accounts      *accounts.Store
	factory       accounts.ProviderFactory
	now           func() time.Time
	deleteTimeout time.Duration

	mu    sync.Mutex
	locks map[string]chan struct{} // kunci single-flight per job (kapasitas 1)
}

func NewService(exec *executions.Store, jobsStore *jobs.Store, acc *accounts.Store, factory accounts.ProviderFactory) *Service {
	return &Service{exec: exec, jobs: jobsStore, accounts: acc, factory: factory, now: time.Now,
		deleteTimeout: defaultDeleteTimeout, locks: map[string]chan struct{}{}}
}

func (s *Service) SetClock(f func() time.Time) { s.now = f }

func policyOf(j jobs.Job) Policy {
	return Policy{KeepLast: j.RetentionKeepLast, KeepDays: j.RetentionKeepDays}
}

// lockJob menserialkan Apply pada job yang sama; panggilan kedua menunggu (atau berhenti bila ctx batal).
func (s *Service) lockJob(ctx context.Context, jobID string) (func(), error) {
	s.mu.Lock()
	ch, ok := s.locks[jobID]
	if !ok {
		ch = make(chan struct{}, 1)
		s.locks[jobID] = ch
	}
	s.mu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// effectivePolicy menggabungkan kebijakan job dengan retensi akun storage. keep_last hanya dari job.
// Umur maksimum: keep_days milik job bila diset (lebih spesifik, menang), jika tidak retensi akun
// (accountDays > 0; 0 = nonaktif).
func effectivePolicy(job Policy, accountDays int) Policy {
	p := job
	if p.KeepDays == nil && accountDays > 0 {
		d := accountDays
		p.KeepDays = &d
	}
	return p
}

// candidates mengelompokkan objek sukses per akun, lalu menerapkan kebijakan efektif per kelompok
// (kebijakan job + retensi akun). Hanya objek yang tercatat di database Vaultory yang pernah dipertimbangkan.
func (s *Service) candidates(ctx context.Context, j jobs.Job) ([]Candidate, error) {
	jobPolicy := policyOf(j)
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
		accDays, err := s.accounts.RetentionDays(ctx, accID)
		if err != nil {
			return nil, fmt.Errorf("account %s retention: %w", accID, err)
		}
		p := effectivePolicy(jobPolicy, accDays)
		if !p.Active() {
			continue
		}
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
	// Terlama dulu: bila batas per putaran berlaku, objek paling tua dihapus lebih dulu. Deterministik.
	sort.SliceStable(out, func(i, k int) bool {
		if !out[i].Created.Equal(out[k].Created) {
			return out[i].Created.Before(out[k].Created)
		}
		return out[i].DestID < out[k].DestID
	})
	return out, nil
}

// Preview (dry-run) mengembalikan semua objek yang akan dihapus (terlama dulu) tanpa menghapus apa pun.
// Perhatikan: Apply hanya memproses maxDeletesPerRun pertama; gunakan PreviewPlan untuk mengetahuinya.
func (s *Service) Preview(ctx context.Context, jobID string) ([]Candidate, error) {
	j, err := s.jobs.Get(ctx, jobID)
	if err != nil {
		return nil, err
	}
	return s.candidates(ctx, j)
}

// PreviewPlan seperti Preview, ditambah total dan penanda apakah batas per putaran berlaku.
func (s *Service) PreviewPlan(ctx context.Context, jobID string) (Plan, error) {
	c, err := s.Preview(ctx, jobID)
	if err != nil {
		return Plan{}, err
	}
	if c == nil {
		c = []Candidate{}
	}
	return Plan{Candidates: c, Total: len(c), Limit: maxDeletesPerRun, Truncated: len(c) > maxDeletesPerRun}, nil
}

// Apply menghapus kandidat, terlama dulu (maks maxDeletesPerRun per panggilan). Panggilan pada job yang sama
// diserialkan. Kegagalan satu objek dicatat dan tidak
// menghentikan yang lain. Pembatalan ctx menghentikan proses dan mengembalikan hasil sebagian beserta ctx.Err().
func (s *Service) Apply(ctx context.Context, jobID string) (Result, error) {
	unlock, err := s.lockJob(ctx, jobID)
	if err != nil {
		return Result{}, err
	}
	defer unlock()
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
	secs := map[string]storage.Secrets{} // rahasia akun untuk menyensor pesan error provider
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
			var sec storage.Secrets
			prov, sec, err = s.provider(ctx, c.AccountID)
			if err != nil {
				failedAcc[c.AccountID] = true
				msg := fmt.Sprintf("account %s unavailable, nothing deleted there: %s", c.AccountName, sec.Scrub(err.Error()))
				res.Errors = append(res.Errors, msg)
				s.log(ctx, &res, c.ExecutionID, "warn", "retention skipped: "+msg)
				continue
			}
			provs[c.AccountID] = prov
			secs[c.AccountID] = sec
		}
		if err := s.deleteOne(ctx, prov, c); err != nil {
			msg := fmt.Sprintf("%s on %s: %s", c.ObjectKey, c.AccountName, secs[c.AccountID].Scrub(err.Error()))
			res.Errors = append(res.Errors, msg)
			s.log(ctx, &res, c.ExecutionID, "warn", "retention failed to delete "+msg)
			continue
		}
		res.Deleted++
		s.log(ctx, &res, c.ExecutionID, "info", fmt.Sprintf("retention deleted %s from %s", c.ObjectKey, c.AccountName))
	}
	return res, nil
}

// log menulis log eksekusi; kegagalan menulis log tidak menghentikan retention tetapi dilaporkan sebagai peringatan.
func (s *Service) log(ctx context.Context, res *Result, executionID, level, msg string) {
	if err := s.exec.AddLog(ctx, executionID, level, string(domain.StageNone), msg); err != nil {
		res.Errors = append(res.Errors, fmt.Sprintf("warning: log write failed for execution %s: %v", executionID, err))
	}
}

// provider membangun provider akun dan mengembalikan rahasianya agar pemanggil bisa menyensor pesan error.
// Bila akun tak bisa dimuat, rahasia kosong (tak ada yang bisa bocor dari akun yang tak terbaca).
func (s *Service) provider(ctx context.Context, accountID string) (storage.Provider, storage.Secrets, error) {
	acc, err := s.accounts.Get(ctx, accountID)
	if err != nil {
		return nil, storage.Secrets{}, err
	}
	prov, err := s.factory.Build(ctx, acc)
	if err != nil {
		return nil, acc.Secrets, err
	}
	if prov == nil {
		return nil, acc.Secrets, errors.New("no provider")
	}
	return prov, acc.Secrets, nil
}

// deleteOne menghapus objek jauh lebih dulu, baru menandai deleted_at. Key dari DB divalidasi CleanKey
// (relatif, tanpa "..", tanpa karakter kontrol) sehingga tidak bisa keluar dari akar akun.
func (s *Service) deleteOne(ctx context.Context, prov storage.Provider, c Candidate) error {
	key, err := storage.CleanKey(c.ObjectKey)
	if err != nil {
		return err
	}
	dctx, cancel := context.WithTimeout(ctx, s.deleteTimeout)
	defer cancel()
	if err := prov.Delete(dctx, key); err != nil && !errors.Is(err, storage.ErrNotFound) {
		return err
	}
	return s.exec.MarkDestDeleted(ctx, c.DestID)
}

// Sweep menerapkan retention pada semua job (kebijakan job dan/atau retensi akun storage-nya); mengembalikan total objek terhapus.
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

package worker

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"time"

	"vaultory/internal/accounts"
	"vaultory/internal/backup/files"
	"vaultory/internal/backup/pipeline"
	"vaultory/internal/config"
	"vaultory/internal/connections"
	"vaultory/internal/domain"
	"vaultory/internal/events"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
	"vaultory/internal/retention"
	"vaultory/internal/storage"
)

// ErrCancelled dipakai sebagai cause pembatalan oleh user (beda dari shutdown aplikasi).
var ErrCancelled = errors.New("execution cancelled by user")

type permanentError struct{ err error }

func (p permanentError) Error() string { return p.err.Error() }
func (p permanentError) Unwrap() error { return p.err }

func permanent(format string, a ...any) error { return permanentError{fmt.Errorf(format, a...)} }

type logFunc func(level string, stage domain.Stage, msg string)

type ArtifactBuilder interface {
	Database(ctx context.Context, job pipeline.DBJob) (pipeline.Result, error)
	Files(ctx context.Context, job pipeline.FilesJob) (pipeline.Result, error)
}

type BuilderFactory func(onStage func(domain.Stage), log func(level string, stage domain.Stage, msg string)) ArtifactBuilder

type HealthChecker interface {
	Check(ctx context.Context, t domain.DBTarget) domain.HealthResult
}

type HealthRecorder interface {
	Save(ctx context.Context, connectionID string, r domain.HealthResult) (bool, error)
}

type Retainer interface {
	Apply(ctx context.Context, jobID string) (retention.Result, error)
}

type Publisher interface{ Publish(e events.Event) }

type nopPublisher struct{}

func (nopPublisher) Publish(events.Event) {}

type Deps struct {
	Exec       *executions.Store
	Jobs       *jobs.Store
	Conns      *connections.Store
	Accounts   *accounts.Store
	Factory    accounts.ProviderFactory
	NewBuilder BuilderFactory
	Checker    HealthChecker
	Health     HealthRecorder
	Retention  Retainer
	Events     Publisher
	Cfg        config.WorkerConfig
	StagingDir string
	Now        func() time.Time
	Sleep      func(ctx context.Context, d time.Duration) error
	Rand       func() float64
}

type Runner struct{ d Deps }

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func NewRunner(d Deps) *Runner {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Sleep == nil {
		d.Sleep = sleepCtx
	}
	if d.Rand == nil {
		d.Rand = rand.Float64
	}
	if d.Events == nil {
		d.Events = nopPublisher{}
	}
	return &Runner{d: d}
}

func (r *Runner) emitExec(e executions.Execution, status domain.Status, stage domain.Stage) {
	r.d.Events.Publish(events.Event{Type: "execution.updated", Data: map[string]any{
		"id": e.ID, "job_id": e.JobID, "status": status, "stage": stage}})
}

func (r *Runner) setStage(ctx context.Context, e executions.Execution, s domain.Stage) {
	r.d.Exec.SetStage(ctx, e.ID, s)
	r.emitExec(e, domain.StatusRunning, s)
}

func (r *Runner) finish(ctx context.Context, e executions.Execution, status domain.Status, msg string, files, bytes int64) {
	if err := r.d.Exec.Finish(ctx, e.ID, status, msg, files, bytes); err != nil {
		r.d.Exec.AddLog(ctx, e.ID, "error", "", "cannot record final status: "+err.Error())
		return
	}
	r.d.Exec.AddLog(ctx, e.ID, levelFor(status), "", fmt.Sprintf("execution %s", status))
	r.emitExec(e, status, domain.StageNone)
}

func levelFor(s domain.Status) string {
	switch s {
	case domain.StatusSucceeded:
		return "info"
	case domain.StatusCancelled, domain.StatusInterrupted, domain.StatusPartial:
		return "warn"
	}
	return "error"
}

// Run menjalankan satu eksekusi yang sudah diklaim (status running) sampai status akhir.
// ctx dibatalkan dengan cause ErrCancelled → cancelled; pembatalan lain → interrupted.
func (r *Runner) Run(ctx context.Context, e executions.Execution) {
	fctx := context.WithoutCancel(ctx) // penulisan status akhir tidak boleh ikut dibatalkan
	logf := func(level string, stage domain.Stage, msg string) {
		r.d.Exec.AddLog(fctx, e.ID, level, string(stage), msg)
	}

	job, err := r.d.Jobs.Get(fctx, e.JobID)
	if err != nil {
		r.finish(fctx, e, domain.StatusFailed, "job unavailable: "+err.Error(), e.FilesCount, e.BytesProcessed)
		return
	}
	art, err := r.d.Exec.ArtifactFor(fctx, e.ID)
	if err != nil {
		r.finish(fctx, e, domain.StatusFailed, "cannot read artifact state: "+err.Error(), e.FilesCount, e.BytesProcessed)
		return
	}

	switch {
	case art == nil:
		built, berr := r.build(ctx, e, job, logf)
		if berr != nil {
			os.RemoveAll(filepath.Join(r.d.StagingDir, e.ID))
			r.abort(ctx, e, nil, berr, 0, 0)
			return
		}
		art = &built.art
		e.FilesCount, e.BytesProcessed = built.files, built.bytes
	case !art.Staged || !fileExists(art.StagingPath):
		r.finish(fctx, e, domain.StatusFailed, "staged artifact is no longer available; run the job again", e.FilesCount, e.BytesProcessed)
		return
	default:
		logf("info", domain.StageUploading, "resuming from staged artifact "+art.FileName)
	}

	r.upload(ctx, e, art, logf)
	// Pembatalan yang datang setelah semua destinasi selesai tidak membatalkan hasilnya.
	if ctx.Err() != nil && r.hasUnfinished(fctx, e.ID) {
		r.abort(ctx, e, art, ctx.Err(), e.FilesCount, e.BytesProcessed)
		return
	}
	r.conclude(fctx, e, job, art, logf)
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

type built struct {
	art          executions.Artifact
	files, bytes int64
}

func (r *Runner) build(ctx context.Context, e executions.Execution, job jobs.Job, logf logFunc) (built, error) {
	tries := 1 + r.d.Cfg.RetryAttempts
	initial := time.Duration(r.d.Cfg.RetryInitialDelaySeconds) * time.Second
	max := time.Duration(r.d.Cfg.RetryMaxDelaySeconds) * time.Second
	for attempt := 1; ; attempt++ {
		b, err := r.buildOnce(ctx, e, job, logf)
		if err == nil {
			return b, nil
		}
		var perm permanentError
		if ctx.Err() != nil || errors.As(err, &perm) || attempt >= tries {
			return built{}, err
		}
		delay := Backoff(attempt, initial, max, r.d.Rand)
		logf("warn", domain.StageNone, fmt.Sprintf("build attempt %d/%d failed: %v; retrying in %s", attempt, tries, err, delay.Round(time.Second)))
		if err := r.d.Sleep(ctx, delay); err != nil {
			return built{}, err
		}
	}
}

func (r *Runner) buildOnce(ctx context.Context, e executions.Execution, job jobs.Job, logf logFunc) (built, error) {
	fctx := context.WithoutCancel(ctx)
	b := r.d.NewBuilder(func(s domain.Stage) { r.setStage(fctx, e, s) }, logf)

	var res pipeline.Result
	var err error
	switch job.Type {
	case jobs.TypeDatabase:
		target, terr := r.d.Conns.Target(ctx, job.ConnectionID)
		if terr != nil {
			return built{}, permanent("database connection unavailable: %v", terr)
		}
		if herr := r.healthGate(ctx, job, target, logf); herr != nil {
			return built{}, herr
		}
		res, err = b.Database(ctx, pipeline.DBJob{ExecutionID: e.ID, Name: job.Name, Target: target, ZipLevel: job.ZipLevel})
	case jobs.TypeFiles:
		cfg, perr := files.ParseConfig(string(job.FilesConfig))
		if perr != nil {
			return built{}, permanent("%v", perr)
		}
		res, err = b.Files(ctx, pipeline.FilesJob{ExecutionID: e.ID, Name: job.Name, Config: cfg, ZipLevel: job.ZipLevel})
	default:
		return built{}, permanent("unknown job type %q", job.Type)
	}
	if err != nil {
		return built{}, err
	}

	art, err := r.d.Exec.SaveArtifact(fctx, executions.Artifact{ExecutionID: e.ID, FileName: res.FileName,
		SizeBytes: res.Size, SHA256: res.SHA256, StagingPath: res.Path})
	if err != nil {
		return built{}, permanent("cannot record artifact: %v", err)
	}
	slug := pipeline.Slug(job.Name)
	specs := make([]executions.DestSpec, 0, len(job.Destinations))
	for _, d := range job.Destinations {
		specs = append(specs, executions.DestSpec{AccountID: d.AccountID, ObjectKey: storage.JoinKey(d.RemoteDir, slug, res.FileName)})
	}
	if err := r.d.Exec.CreateDestinations(fctx, e.ID, specs); err != nil {
		return built{}, permanent("cannot create destinations: %v", err)
	}
	logf("info", domain.StageValidating, fmt.Sprintf("artifact %s ready (%d bytes)", res.FileName, res.Size))
	return built{art: art, files: res.FilesCount, bytes: res.Bytes}, nil
}

// healthGate memeriksa database sebelum dump agar kegagalan konfigurasi/jaringan cepat terlihat.
func (r *Runner) healthGate(ctx context.Context, job jobs.Job, target domain.DBTarget, logf logFunc) error {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	res := r.d.Checker.Check(cctx, target)
	// Pemeriksaan yang terputus karena pembatalan bukan pengamatan nyata: jangan dicatat/dipublikasikan.
	if ctx.Err() == nil {
		if changed, err := r.d.Health.Save(context.WithoutCancel(ctx), job.ConnectionID, res); err == nil && changed {
			r.d.Events.Publish(events.Event{Type: "health.changed", Data: map[string]any{
				"connection_id": job.ConnectionID, "status": res.Status, "message": res.Message}})
		}
	}
	switch res.Status {
	case domain.Unhealthy:
		return permanent("database health check failed: %s", res.Message)
	case domain.Degraded:
		logf("warn", domain.StageDumping, "database health is degraded: "+res.Message)
	}
	logf("info", domain.StageDumping, fmt.Sprintf("database health check: %s (%d ms)", res.Status, res.LatencyMS))
	return nil
}

// abort menutup eksekusi yang berhenti sebelum selesai: cancel user, shutdown, atau kegagalan build.
func (r *Runner) abort(ctx context.Context, e executions.Execution, art *executions.Artifact, cause error, files, bytes int64) {
	fctx := context.WithoutCancel(ctx)
	switch {
	case ctx.Err() != nil && errors.Is(context.Cause(ctx), ErrCancelled):
		r.skipUnfinished(fctx, e.ID, "cancelled")
		if art != nil {
			r.cleanStaging(fctx, e.ID, art)
		} else {
			os.RemoveAll(filepath.Join(r.d.StagingDir, e.ID))
		}
		r.finish(fctx, e, domain.StatusCancelled, "cancelled by user", files, bytes)
	case ctx.Err() != nil:
		r.finish(fctx, e, domain.StatusInterrupted, "interrupted by application shutdown", files, bytes)
	default:
		r.finish(fctx, e, domain.StatusFailed, cause.Error(), files, bytes)
	}
}

func (r *Runner) skipUnfinished(ctx context.Context, execID, reason string) {
	dests, err := r.d.Exec.Destinations(ctx, execID)
	if err != nil {
		return
	}
	for _, d := range dests {
		if unfinished(d) {
			r.d.Exec.MarkDestSkipped(ctx, d.ID, reason)
		}
	}
}

// unfinished: destinasi masih punya pekerjaan (belum mulai, sedang diunggah, atau menunggu retry).
func unfinished(d executions.Destination) bool {
	return d.Status == domain.DestPending || d.Status == domain.DestUploading || (d.Status == domain.DestFailed && d.NextRetryAt != nil)
}

// hasUnfinished melaporkan apakah eksekusi masih punya destinasi yang belum selesai. Bila destinasi tidak
// bisa dibaca, dianggap masih ada (aman: eksekusi diperlakukan sebagai terputus).
func (r *Runner) hasUnfinished(ctx context.Context, execID string) bool {
	dests, err := r.d.Exec.Destinations(ctx, execID)
	if err != nil {
		return true
	}
	for _, d := range dests {
		if unfinished(d) {
			return true
		}
	}
	return false
}

// cleanStaging menghapus folder artifact eksekusi, hanya bila berada di bawah StagingDir.
func (r *Runner) cleanStaging(ctx context.Context, execID string, art *executions.Artifact) {
	dir := filepath.Clean(filepath.Dir(art.StagingPath))
	root := filepath.Clean(r.d.StagingDir) + string(filepath.Separator)
	if strings.HasPrefix(dir+string(filepath.Separator), root) && dir != filepath.Clean(r.d.StagingDir) {
		os.RemoveAll(dir)
	}
	r.d.Exec.ClearStaging(ctx, execID)
}

// conclude menentukan status akhir dari keadaan semua destinasi, membersihkan staging dan menjalankan retention.
func (r *Runner) conclude(ctx context.Context, e executions.Execution, job jobs.Job, art *executions.Artifact, logf logFunc) {
	dests, err := r.d.Exec.Destinations(ctx, e.ID)
	if err != nil {
		r.finish(ctx, e, domain.StatusFailed, "cannot read destinations: "+err.Error(), e.FilesCount, e.BytesProcessed)
		return
	}
	ok := 0
	var failedNames []string
	for _, d := range dests {
		if d.Status == domain.DestSucceeded {
			ok++
		} else {
			failedNames = append(failedNames, d.AccountName)
		}
	}
	switch {
	case len(dests) > 0 && ok == len(dests):
		r.cleanStaging(ctx, e.ID, art)
		r.finish(ctx, e, domain.StatusSucceeded, "", e.FilesCount, e.BytesProcessed)
	case ok > 0:
		r.finish(ctx, e, domain.StatusPartial,
			fmt.Sprintf("%d of %d destinations failed: %s", len(dests)-ok, len(dests), strings.Join(failedNames, ", ")),
			e.FilesCount, e.BytesProcessed)
	default:
		r.finish(ctx, e, domain.StatusFailed, "all destinations failed", e.FilesCount, e.BytesProcessed)
	}
	if ok > 0 && r.d.Retention != nil {
		if res, err := r.d.Retention.Apply(ctx, job.ID); err != nil {
			logf("warn", domain.StageNone, "retention failed: "+err.Error())
		} else if res.Deleted > 0 {
			logf("info", domain.StageNone, fmt.Sprintf("retention removed %d old artifact(s)", res.Deleted))
		}
	}
}

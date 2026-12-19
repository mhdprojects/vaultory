package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"vaultory/internal/accounts"
	"vaultory/internal/domain"
	"vaultory/internal/events"
	"vaultory/internal/executions"
	"vaultory/internal/storage"
)

const maxParallelUploads = 3

type countingReader struct {
	r interface{ Read([]byte) (int, error) }
	n atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// upload mengunggah ke semua destinasi yang belum selesai, mengulang yang gagal sesuai jadwal backoff,
// sampai tidak ada lagi pekerjaan atau ctx dibatalkan. Tiap destinasi independen.
// Bila status destinasi tidak bisa disimpan, upload berhenti agar tidak berputar/mengunggah ulang tanpa batas;
// destinasi yang belum selesai lalu dihitung gagal oleh conclude dan staging dipertahankan untuk retry manual.
func (r *Runner) upload(ctx context.Context, e executions.Execution, art *executions.Artifact, logf logFunc) {
	fctx := context.WithoutCancel(ctx)
	r.setStage(fctx, e, domain.StageUploading)
	asOf := r.d.Now()
	for ctx.Err() == nil {
		if n := r.d.Now(); n.After(asOf) {
			asOf = n
		}
		dests, err := r.d.Exec.Destinations(fctx, e.ID)
		if err != nil {
			logf("error", domain.StageUploading, "cannot read destinations: "+err.Error())
			return
		}
		var due []executions.Destination
		var wake *time.Time
		for _, d := range dests {
			switch {
			case d.Status == domain.DestPending, d.Status == domain.DestUploading:
				due = append(due, d)
			case d.Status == domain.DestFailed && d.NextRetryAt != nil:
				if !d.NextRetryAt.After(asOf) {
					due = append(due, d)
				} else if wake == nil || d.NextRetryAt.Before(*wake) {
					t := *d.NextRetryAt
					wake = &t
				}
			}
		}
		if len(due) > 0 {
			if !r.uploadBatch(ctx, e, due, art, logf) {
				logf("error", domain.StageUploading, "cannot record upload state; stopping")
				slog.Error("cannot record upload state; stopping", "execution", e.ID)
				return
			}
			continue
		}
		if wake == nil {
			return
		}
		wait := wake.Sub(asOf)
		logf("info", domain.StageUploading, fmt.Sprintf("waiting %s before retrying failed destinations", wait.Round(time.Second)))
		if err := r.d.Sleep(ctx, wait); err != nil {
			return
		}
		asOf = *wake
	}
}

// uploadBatch mengunggah destinasi due secara paralel. false bila ada status destinasi yang gagal disimpan.
func (r *Runner) uploadBatch(ctx context.Context, e executions.Execution, due []executions.Destination, art *executions.Artifact, logf logFunc) bool {
	sem := make(chan struct{}, maxParallelUploads)
	var wg sync.WaitGroup
	var lost atomic.Bool
	for _, d := range due {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if !r.uploadOne(ctx, e, d, art, logf) {
				lost.Store(true)
			}
		}()
	}
	wg.Wait()
	return !lost.Load()
}

func (r *Runner) emitDest(e executions.Execution, d executions.Destination, status domain.DestStatus, bytes int64) {
	r.d.Events.Publish(events.Event{Type: "destination.updated", Data: map[string]any{
		"execution_id": e.ID, "id": d.ID, "account_id": d.AccountID, "status": status, "bytes_uploaded": bytes}})
}

// uploadOne melakukan satu percobaan upload ke d. false bila status destinasi tidak bisa disimpan
// (MarkDestUploading/MarkDestSucceeded/MarkDestFailed gagal).
func (r *Runner) uploadOne(ctx context.Context, e executions.Execution, d executions.Destination, art *executions.Artifact, logf logFunc) bool {
	fctx := context.WithoutCancel(ctx)
	if err := r.d.Exec.MarkDestUploading(fctx, d.ID); err != nil {
		logf("error", domain.StageUploading, "cannot start upload to "+d.AccountName+": "+err.Error())
		return false
	}
	attempt := d.Attempts + 1
	r.emitDest(e, d, domain.DestUploading, 0)
	logf("info", domain.StageUploading, fmt.Sprintf("uploading to %s (attempt %d)", d.AccountName, attempt))

	err := r.transfer(ctx, e, d, art)
	if err == nil {
		if serr := r.d.Exec.MarkDestSucceeded(fctx, d.ID, art.SizeBytes); serr != nil {
			logf("error", domain.StageUploading, fmt.Sprintf("uploaded to %s but cannot record it: %v", d.AccountName, serr))
			return false
		}
		logf("info", domain.StageUploading, "uploaded to "+d.AccountName)
		r.emitDest(e, d, domain.DestSucceeded, art.SizeBytes)
		return true
	}
	if ctx.Err() != nil {
		return true // dibatalkan: status diurus oleh abort()
	}
	var next *time.Time
	if attempt <= r.d.Cfg.RetryAttempts {
		delay := Backoff(attempt, time.Duration(r.d.Cfg.RetryInitialDelaySeconds)*time.Second,
			time.Duration(r.d.Cfg.RetryMaxDelaySeconds)*time.Second, r.d.Rand)
		t := r.d.Now().Add(delay)
		next = &t
	}
	if serr := r.d.Exec.MarkDestFailed(fctx, d.ID, err.Error(), next); serr != nil {
		logf("error", domain.StageUploading, fmt.Sprintf("upload to %s failed: %v; cannot record the failure: %v", d.AccountName, err, serr))
		return false
	}
	if next != nil {
		logf("warn", domain.StageUploading, fmt.Sprintf("upload to %s failed: %v (will retry)", d.AccountName, err))
	} else {
		logf("error", domain.StageUploading, fmt.Sprintf("upload to %s failed: %v", d.AccountName, err))
	}
	r.emitDest(e, d, domain.DestFailed, 0)
	return true
}

// transfer mengunggah file staging ke satu destinasi lalu memverifikasi ukuran di sisi remote.
// Pesan error sudah di-redact dari rahasia akun.
func (r *Runner) transfer(ctx context.Context, e executions.Execution, d executions.Destination, art *executions.Artifact) error {
	acc, err := r.d.Accounts.Get(ctx, d.AccountID)
	if err != nil {
		return fmt.Errorf("storage account unavailable: %w", err)
	}
	if err := r.transferWith(ctx, e, d, art, acc); err != nil {
		return errors.New(redactSecrets(err.Error(), acc.Secrets))
	}
	return nil
}

// redactSecrets memakai storage.Secrets.Scrub (termasuk bentuk URL/JSON-escaped), lalu tetap menyensor
// nilai mentah yang dilewati Scrub (AccessKey, nilai pendek) seperti perilaku sebelumnya.
func redactSecrets(msg string, s storage.Secrets) string {
	msg = s.Scrub(msg)
	for _, v := range []string{s.Password, s.PrivateKey, s.Passphrase, s.ClientSecret, s.RefreshToken, s.AccessKey, s.SecretKey} {
		if v != "" {
			msg = strings.ReplaceAll(msg, v, "***")
		}
	}
	return msg
}

func (r *Runner) transferWith(ctx context.Context, e executions.Execution, d executions.Destination, art *executions.Artifact, acc accounts.Account) error {
	prov, err := r.d.Factory.Build(ctx, acc)
	if err != nil {
		return err
	}
	f, err := os.Open(art.StagingPath)
	if err != nil {
		return fmt.Errorf("cannot open staged artifact: %w", err)
	}
	defer f.Close()

	cr := &countingReader{r: f}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				n := cr.n.Load()
				r.d.Exec.SetDestProgress(context.WithoutCancel(ctx), d.ID, n)
				r.emitDest(e, d, domain.DestUploading, n)
			}
		}
	}()
	uerr := prov.Upload(ctx, d.ObjectKey, cr, art.SizeBytes)
	close(stop)
	wg.Wait()
	if uerr != nil {
		return uerr
	}
	obj, err := prov.Stat(ctx, d.ObjectKey)
	if err != nil {
		return fmt.Errorf("upload verification failed: %w", err)
	}
	if obj.Size != art.SizeBytes {
		return fmt.Errorf("upload verification failed: remote size %d, expected %d", obj.Size, art.SizeBytes)
	}
	return nil
}

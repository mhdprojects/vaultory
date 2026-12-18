package worker

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"vaultory/internal/executions"
)

// Recover dijalankan sekali saat startup, sebelum pool dan scheduler berjalan.
//  1. Semua eksekusi running → interrupted (prosesnya sudah mati).
//  2. Eksekusi interrupted dalam 24 jam terakhir yang masih punya artifact di staging di-requeue; worker
//     melanjutkan upload dari artifact itu tanpa dump ulang.
//  3. Eksekusi tanpa artifact (mati saat dump) dibiarkan interrupted — dump tidak diulang otomatis.
func Recover(ctx context.Context, store *executions.Store, now time.Time, log *slog.Logger) (int, error) {
	marked, err := store.MarkRunningInterrupted(ctx)
	if err != nil {
		return 0, err
	}
	recent, err := store.InterruptedSince(ctx, now.Add(-24*time.Hour))
	if err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	requeued := 0
	for _, id := range append(marked, recent...) {
		if seen[id] {
			continue
		}
		seen[id] = true
		switch err := store.Requeue(ctx, id); {
		case err == nil:
			requeued++
			store.AddLog(ctx, id, "info", "", "recovered after restart: resuming upload from staged artifact")
		case errors.Is(err, executions.ErrNoArtifact):
			store.AddLog(ctx, id, "warn", "", "interrupted by restart; no staged artifact to resume, run the job again")
		case errors.Is(err, executions.ErrInvalidTransition):
			// status berubah sejak didaftar (mis. sudah di-requeue atau dibatalkan): tidak ada yang perlu dipulihkan
			log.Warn("recover execution skipped: status is no longer resumable", "execution", id)
		case errors.Is(err, executions.ErrOverlap):
			// Disengaja: requeue diblokir selama ada eksekusi lain (queued/running) dari job yang sama yang
			// melarang overlap. Run ini tetap interrupted, artifact-nya tetap di staging, dan user dapat
			// me-retry upload secara manual setelah eksekusi lain itu selesai.
			log.Warn("recover execution skipped: job already has an active execution", "execution", id)
			store.AddLog(ctx, id, "warn", "", "interrupted by restart; job already has a queued or running execution, run the job again")
		default:
			log.Error("recover execution", "execution", id, "error", err)
		}
	}
	if len(marked) > 0 || requeued > 0 {
		log.Info("startup recovery", "interrupted", len(marked), "requeued", requeued)
	}
	return requeued, nil
}

package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"vaultory/internal/accounts"
	"vaultory/internal/api"
	"vaultory/internal/auth"
	"vaultory/internal/backup/pipeline"
	"vaultory/internal/config"
	"vaultory/internal/connections"
	"vaultory/internal/dashboard"
	"vaultory/internal/database"
	"vaultory/internal/domain"
	"vaultory/internal/events"
	"vaultory/internal/executions"
	"vaultory/internal/health"
	"vaultory/internal/jobs"
	"vaultory/internal/retention"
	"vaultory/internal/scheduler"
	"vaultory/internal/secret"
	"vaultory/internal/settings"
	"vaultory/internal/worker"
	"vaultory/web"
)

// Batas waktu shutdown. Worker diberi waktu untuk menandai eksekusi aktif sebagai interrupted; yang tidak sempat
// dipulihkan oleh worker.Recover saat start berikutnya.
const (
	workerStopTimeout     = 10 * time.Second
	backgroundStopTimeout = 10 * time.Second
	httpShutdownTimeout   = 15 * time.Second
)

// Run menyiapkan semua dependensi lalu melayani HTTP sampai ctx dibatalkan.
//
// Urutan start: database → recovery (sebelum worker/scheduler berjalan) → pool → scheduler → monitor dan
// maintenance → HTTP. Urutan shutdown: scheduler → monitor/maintenance/pool (context dibatalkan tanpa cause
// ErrCancelled, sehingga eksekusi running berakhir interrupted dengan staging tetap ada) → HTTP (stream SSE ditutup
// lewat hub.Close) → database ditutup paling akhir (defer pertama).
func Run(ctx context.Context, cfg *config.Config, version string, log *slog.Logger) error {
	for _, dir := range []string{cfg.DataDir, cfg.StagingDir(), cfg.TempDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}

	db, err := database.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	defer db.Close()
	if err := database.Migrate(db); err != nil {
		return err
	}

	key, err := secret.ResolveKey(os.Getenv("VAULTORY_MASTER_KEY"), cfg.MasterKeyFile)
	if err != nil {
		return err
	}
	box, err := secret.NewBox(key)
	if err != nil { // gagal cepat bila key tidak valid
		return err
	}

	hub := events.NewHub()

	accStore := accounts.NewStore(db, box)
	factory := accounts.NewFactory()
	redirectURL := cfg.OAuthRedirectURL()
	accountSvc := accounts.NewService(accStore, factory, redirectURL)
	log.Info("google drive oauth redirect uri (register this in Google Cloud Console)", "uri", redirectURL)

	authStore := auth.NewStore(db)
	authSvc := auth.NewService(authStore, auth.NewLimiter(5, 15*time.Minute), 12*time.Hour)

	connStore := connections.NewStore(db, box)
	execStore := executions.NewStore(db)
	jobStore := jobs.NewStore(db)
	settingsStore := settings.New(db)
	healthStore := health.NewStore(db)
	checker := health.NewChecker(health.DefaultDeps())
	healthSvc := health.NewService(checker.Check, healthStore, func(id string, res domain.HealthResult) {
		hub.Publish(events.Event{Type: "health.changed", Data: map[string]any{
			"connection_id": id, "status": res.Status, "message": res.Message}})
	})
	retSvc := retention.NewService(execStore, jobStore, accStore, factory)

	stagingDir, tempDir := cfg.StagingDir(), cfg.TempDir()
	runner := worker.NewRunner(worker.Deps{
		Exec: execStore, Jobs: jobStore, Conns: connStore, Accounts: accStore, Factory: factory,
		NewBuilder: func(onStage func(domain.Stage), logf func(string, domain.Stage, string)) worker.ArtifactBuilder {
			b := pipeline.NewBuilder(pipeline.DefaultDeps(), stagingDir, tempDir)
			b.OnStage, b.Log = onStage, logf
			return b
		},
		Checker: checker, Health: healthStore, Retention: retSvc, Events: hub,
		Cfg: cfg.Worker, StagingDir: stagingDir,
	})
	pool := worker.NewPool(execStore, runner, cfg.Worker.MaxConcurrentJobs, log)
	pool.SetPoll(time.Duration(cfg.Worker.PollIntervalMillis) * time.Millisecond)

	sched := scheduler.New(jobStore, execStore, pool.Wake, func(ctx context.Context) string {
		v, err := settingsStore.MissedRunPolicy(ctx)
		if err != nil {
			log.Error("read missed-run policy; using default", "error", err, "default", settings.PolicyRunOnce)
			return settings.PolicyRunOnce
		}
		return v
	}, log)
	jobStore.OnChange = func() {
		if err := sched.Sync(context.Background()); err != nil {
			log.Error("scheduler sync", "error", err)
		}
	}

	dash := dashboard.New(execStore, sched, health.StatusSource{Store: healthStore, Conns: connStore})

	if !cfg.IsLoopback() {
		log.Warn("listening on a non-loopback address; put Vaultory behind HTTPS (reverse proxy)", "listen", cfg.Server.Listen)
	}
	// Bind lebih dulu agar port yang sudah dipakai gagal cepat, sebelum worker/scheduler dinyalakan. Koneksi yang
	// masuk menunggu di backlog sampai Serve dipanggil setelah recovery dan runtime siap.
	ln, err := net.Listen("tcp", cfg.Server.Listen)
	if err != nil {
		return err
	}
	defer ln.Close() // no-op setelah Serve/Shutdown; menutup listener bila kita keluar sebelum Serve

	// 1) pemulihan dulu, sebelum pool/scheduler berjalan
	if _, err := worker.Recover(ctx, execStore, time.Now(), log); err != nil {
		return fmt.Errorf("startup recovery: %w", err)
	}

	dist, err := web.Dist()
	if err != nil {
		return fmt.Errorf("embedded frontend: %w", err)
	}

	// 2) runtime. workCtx sengaja tidak diturunkan dari ctx: shutdown membatalkannya sendiri sesuai urutan.
	// Pembatalan biasa (cause context.Canceled, bukan worker.ErrCancelled) membuat eksekusi running berakhir
	// interrupted dengan artifact staging tetap ada, sehingga bisa dilanjutkan oleh Recover.
	workCtx, stopWork := context.WithCancel(context.Background())
	defer stopWork()
	pool.Start(workCtx)
	var bg sync.WaitGroup
	stopRuntime := func() {
		sched.Stop()
		stopWork()
		if !pool.Wait(workerStopTimeout) {
			log.Warn("workers did not stop in time; unfinished executions will be recovered on next start")
		}
		if !waitTimeout(&bg, backgroundStopTimeout) {
			log.Warn("background tasks did not stop in time")
		}
	}
	if err := sched.Start(ctx); err != nil {
		stopRuntime()
		return fmt.Errorf("scheduler: %w", err)
	}
	monitor := health.NewMonitor(connStore, healthSvc, healthStore, cfg.Health.MaxConcurrent, cfg.Health.RetentionDays, log)
	maint := &worker.Maintenance{Exec: execStore, Retention: retSvc, StagingDir: stagingDir,
		StagingMaxAge: cfg.StagingMaxAge(), PurgeSessions: authStore.PurgeExpired, PruneHealth: monitor.Prune, Log: log,
		StagingMaxAgeFn: func(ctx context.Context) time.Duration {
			// dibaca tiap siklus: perubahan dari halaman Settings berlaku tanpa restart
			days, err := settingsStore.StagingRetentionDays(ctx, cfg.Worker.StagingRetentionDays)
			if err != nil {
				log.Error("read staging retention setting; using config default", "error", err, "days", days)
			}
			return time.Duration(days) * 24 * time.Hour
		}}
	bg.Add(2)
	go func() { defer bg.Done(); monitor.Run(workCtx) }()
	go func() { defer bg.Done(); maint.Run(workCtx) }()

	srv := &http.Server{
		Addr: cfg.Server.Listen,
		Handler: api.NewRouter(api.Deps{
			Auth: authSvc, Accounts: accountSvc, Connections: connStore, Jobs: jobStore, Execs: execStore,
			Health: healthSvc, Retention: retSvc, Dashboard: dash, Hub: hub, Pool: pool,
			Settings: settingsStore, StagingRetentionDefault: cfg.Worker.StagingRetentionDays,
			Version: version, PublicURL: cfg.Server.PublicURL, SPA: api.NewSPA(dist)}),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		// Sengaja tanpa WriteTimeout: stream SSE /events berumur panjang (handler memakai deadline per-tulis).
	}
	// Shutdown tidak menunggu handler SSE selesai sendiri: tutup semua subscription agar stream berakhir.
	srv.RegisterOnShutdown(hub.Close)

	errCh := make(chan error, 1)
	go func() {
		log.Info("vaultory started", "listen", cfg.Server.Listen, "version", version)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	var serveErr error
	select {
	case serveErr = <-errCh:
	case <-ctx.Done():
	}

	log.Info("shutting down")
	stopRuntime()

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), httpShutdownTimeout)
	defer cancelShutdown()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		srv.Close()
		if serveErr == nil {
			serveErr = fmt.Errorf("http shutdown: %w", err)
		}
	}
	return serveErr
}

// waitTimeout menunggu wg selesai; false bila melewati batas waktu.
func waitTimeout(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

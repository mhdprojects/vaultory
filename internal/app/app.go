package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"vaultory/internal/accounts"
	"vaultory/internal/api"
	"vaultory/internal/auth"
	"vaultory/internal/config"
	"vaultory/internal/database"
	"vaultory/internal/secret"
)

// Run menyiapkan semua dependensi lalu melayani HTTP sampai ctx dibatalkan.
func Run(ctx context.Context, cfg *config.Config, version string, log *slog.Logger) error {
	for _, dir := range []string{cfg.DataDir, cfg.StagingDir()} {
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
	redirectURL := cfg.OAuthRedirectURL()
	accountSvc := accounts.NewService(accounts.NewStore(db, box), accounts.NewFactory(), redirectURL)
	log.Info("google drive oauth redirect uri (register this in Google Cloud Console)", "uri", redirectURL)

	authSvc := auth.NewService(auth.NewStore(db), auth.NewLimiter(5, 15*time.Minute), 12*time.Hour)

	if !cfg.IsLoopback() {
		log.Warn("listening on a non-loopback address; put Vaultory behind HTTPS (reverse proxy)", "listen", cfg.Server.Listen)
	}

	srv := &http.Server{
		Addr:              cfg.Server.Listen,
		Handler:           api.NewRouter(api.Deps{Auth: authSvc, Accounts: accountSvc, Version: version}),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("vaultory started", "listen", cfg.Server.Listen, "version", version)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

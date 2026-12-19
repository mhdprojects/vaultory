package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"vaultory/internal/app"
	"vaultory/internal/config"
)

// version diisi saat build rilis lewat -ldflags "-X main.version=...".
var version = "dev"

func main() {
	configPath := flag.String("config", "", "path ke config.yaml (opsional)")
	showVersion := flag.Bool("version", false, "tampilkan versi lalu keluar")
	flag.Parse()

	if *showVersion {
		fmt.Println("vaultory", version)
		return
	}

	// Dimulai oleh Windows Service Control Manager: siklus hidup dikendalikan SCM (service_windows.go).
	// Di platform lain selalu false dan proses berjalan seperti biasa (systemd memakai mode ini juga).
	if handled, code := runAsService(*configPath); handled {
		os.Exit(code)
	}

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Error("load config", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := app.Run(ctx, cfg, version, log); err != nil {
		log.Error("fatal", "error", err)
		os.Exit(1)
	}
}

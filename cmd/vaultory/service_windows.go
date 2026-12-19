//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"

	"vaultory/internal/app"
	"vaultory/internal/config"
)

// serviceName: nama layanan sekaligus sumber Windows Event Log (lihat docs/deployment.md).
const serviceName = "Vaultory"

const (
	// startWaitHint menutup pemuatan config dan pembukaan file log sebelum status Running dilaporkan. Galat start
	// app.Run sesudahnya (port dipakai, migrasi gagal) membuat layanan berhenti dengan kode galat.
	startWaitHint = 30 * time.Second
	// stopWaitHint di atas shutdown graceful terburuk app.Run (worker 10s + background 10s + HTTP 15s ≈ 35s).
	stopWaitHint = 45 * time.Second
	// stopHardLimit: batas terakhir menunggu app.Run; lewat dari ini layanan tetap dilaporkan berhenti.
	stopHardLimit = 60 * time.Second
	// stopCheckpointEvery: frekuensi kenaikan CheckPoint saat StopPending agar SCM tahu kita masih maju.
	stopCheckpointEvery = 5 * time.Second
)

// Kode keluar khusus layanan (ServiceSpecificExitCode) saat layanan berhenti TANPA diminta; bukan 0 berarti gagal
// sehingga recovery action SCM (sc.exe failure + failureflag) dapat me-restart layanan. Stop yang diminta
// (Stop/Shutdown) selalu berakhir 0 — galat shutdown hanya dicatat — agar failureflag tidak menyalakan ulang layanan
// yang sengaja dihentikan administrator.
const (
	exitRuntimeError uint32 = 1
	exitConfigError  uint32 = 2
)

// errPanic dikirim ke channel done bila goroutine app.Run panic (sudah dicatat beserta stack).
var errPanic = errors.New("app panicked")

// Event ID untuk Windows Event Log.
const (
	eventStart uint32 = 1
	eventStop  uint32 = 2
	eventError uint32 = 3
)

type winService struct {
	configPath string
	elog       *eventlog.Log // boleh nil bila sumber event log tidak bisa dibuka
	exitCode   uint32        // kode terakhir dari Execute; menjadi exit code proses
}

func (s *winService) info(msg string) {
	if s.elog != nil {
		_ = s.elog.Info(eventStart, msg)
	}
}

func (s *winService) errorf(format string, args ...any) {
	if s.elog != nil {
		_ = s.elog.Error(eventError, fmt.Sprintf(format, args...))
	}
}

// openLog membuka <data_dir>\vaultory.log (append). stderr tidak terhubung ke mana pun saat berjalan sebagai
// layanan, sehingga log aplikasi lengkap ditulis ke file; peristiwa siklus hidup dan galat fatal juga dikirim ke
// Windows Event Log.
func openLog(cfg *config.Config) (*slog.Logger, io.Closer, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("create data dir: %w", err)
	}
	path := filepath.Join(cfg.DataDir, "vaultory.log")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("open log file: %w", err)
	}
	return slog.New(slog.NewJSONHandler(f, nil)), f, nil
}

func (s *winService) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	specific, code := s.execute(req, status)
	s.exitCode = code
	return specific, code
}

func (s *winService) execute(req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending, WaitHint: uint32(startWaitHint / time.Millisecond)}

	cfg, err := config.Load(s.configPath)
	if err != nil {
		s.errorf("load config: %v", err)
		return true, exitConfigError
	}
	log, logFile, err := openLog(cfg)
	if err != nil {
		s.errorf("%v", err)
		return true, exitConfigError
	}
	defer logFile.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		// Panic di goroutine app.Run akan mematikan proses tanpa jejak (stderr tidak terhubung saat layanan).
		// Catat beserta stack ke file log dan Event Log, lalu laporkan sebagai galat agar layanan keluar dengan 1.
		defer func() {
			if r := recover(); r != nil {
				stack := string(debug.Stack())
				log.Error("panic", "panic", fmt.Sprint(r), "stack", stack)
				s.errorf("panic: %v\n%s", r, stack)
				done <- errPanic
			}
		}()
		done <- app.Run(ctx, cfg, version, log)
	}()

	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	s.info(fmt.Sprintf("vaultory %s started (data dir %s)", version, cfg.DataDir))

	for {
		select {
		case err := <-done:
			// app.Run berhenti tanpa diminta SCM (mis. port dipakai, gagal migrasi): laporkan sebagai kegagalan.
			if err == nil {
				err = fmt.Errorf("app stopped unexpectedly")
			}
			log.Error("fatal", "error", err)
			s.errorf("fatal: %v", err)
			return true, exitRuntimeError
		case c := <-req:
			switch c.Cmd {
			case svc.Interrogate:
				status <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				log.Info("service stop requested", "cmd", c.Cmd)
				cancel()
				return s.waitStop(done, req, status, log)
			default:
				log.Warn("unexpected service control request", "cmd", c.Cmd)
			}
		}
	}
}

// waitStop menunggu shutdown graceful app.Run sambil melaporkan StopPending dengan CheckPoint yang naik berkala.
func (s *winService) waitStop(done <-chan error, req <-chan svc.ChangeRequest, status chan<- svc.Status,
	log *slog.Logger) (bool, uint32) {
	checkpoint := uint32(1)
	pending := func() svc.Status {
		return svc.Status{State: svc.StopPending, CheckPoint: checkpoint, WaitHint: uint32(stopWaitHint / time.Millisecond)}
	}
	status <- pending()
	tick := time.NewTicker(stopCheckpointEvery)
	defer tick.Stop()
	deadline := time.NewTimer(stopHardLimit)
	defer deadline.Stop()
	for {
		select {
		case err := <-done:
			if err == errPanic {
				return true, exitRuntimeError
			}
			if err != nil {
				log.Error("shutdown", "error", err)
				s.errorf("shutdown: %v", err)
				return false, 0
			}
			log.Info("service stopped")
			if s.elog != nil {
				_ = s.elog.Info(eventStop, "vaultory stopped")
			}
			return false, 0
		case <-tick.C:
			checkpoint++
			status <- pending()
		case c := <-req:
			if c.Cmd == svc.Interrogate {
				status <- pending()
			}
		case <-deadline.C:
			log.Error("graceful shutdown timed out; unfinished executions will be recovered on next start",
				"timeout", stopHardLimit)
			s.errorf("graceful shutdown timed out after %s", stopHardLimit)
			return false, 0
		}
	}
}

// runAsService menjalankan aplikasi di bawah Service Control Manager bila proses dimulai oleh SCM. Mode konsol
// (Ctrl-C) tidak tersentuh: handled=false dikembalikan saat bukan layanan.
func runAsService(configPath string) (handled bool, exitCode int) {
	isSvc, err := svc.IsWindowsService()
	if err != nil {
		fmt.Fprintf(os.Stderr, "detect windows service: %v\n", err)
		return true, 1
	}
	if !isSvc {
		return false, 0
	}

	s := &winService{configPath: configPath}
	if elog, err := eventlog.Open(serviceName); err == nil {
		s.elog = elog
		defer elog.Close()
	}

	// SCM memulai layanan dengan working directory %WINDIR%\System32. Path relatif (--config, data_dir default
	// "data") diselesaikan terhadap folder executable, sama seperti saat dijalankan dari folder instalasi.
	if exe, err := os.Executable(); err == nil {
		if err := os.Chdir(filepath.Dir(exe)); err != nil {
			s.errorf("chdir to executable dir: %v", err)
			return true, 1
		}
	} else {
		s.errorf("locate executable: %v", err)
		return true, 1
	}

	if err := svc.Run(serviceName, s); err != nil {
		s.errorf("service dispatcher: %v", err)
		return true, 1
	}
	return true, int(s.exitCode)
}

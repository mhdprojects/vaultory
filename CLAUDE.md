# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

Vaultory is a single-binary, backup-first tool: it backs up PostgreSQL/MySQL/MariaDB databases and files/folders into ZIP artifacts and uploads them to multiple storage destinations (Local, FTP/FTPS, SFTP, Google Drive, S3, R2). Go backend (`module vaultory`, pure Go, `CGO_ENABLED=0`, SQLite via `modernc.org/sqlite`) with a React/Vite frontend embedded via `go:embed`. Restore is intentionally **not implemented** (deferred); don't add restore code unless asked.

Code comments, docs, specs and `config.example.yaml` are written in Indonesian — follow that convention when editing existing files. The authoritative design is `docs/superpowers/specs/2026-12-18-vaultory-backup-design.md`; per-phase implementation plans are in `docs/superpowers/plans/`.

## Commands

Backend (repo root):
```
go build ./...
go test ./...                                  # all unit tests
go test ./internal/worker -run TestName        # single test
go test -tags integration ./internal/storage/ftp   # integration-tagged tests (need external services)
go run ./cmd/vaultory -config config.yaml      # run (config optional; copy config.example.yaml)
```

Frontend (`web/`):
```
npm ci
npm run dev        # Vite dev server; proxies /api to 127.0.0.1:8080 (run the Go server alongside)
npm test           # vitest (jsdom); single file: npx vitest run src/pages/Jobs.test.tsx
npm run build      # tsc --noEmit && vite build -> web/dist
```

Release build (frontend + 4 cross-compiled targets + SHA256SUMS into `dist-release/`): `scripts/build.sh` or `powershell -ExecutionPolicy Bypass -File scripts\build.ps1 [-Version x] [-SkipWeb]`. Deployment notes: `docs/deployment.md`, `deploy/vaultory.service`.

## Architecture

Entry: `cmd/vaultory/main.go` → `internal/app.Run`, which is the **composition root** — it wires every store/service by hand (no DI framework) and owns startup/shutdown ordering. Read its doc comment before changing lifecycle: start = DB → migrate → recovery (`worker.Recover`, before pool/scheduler) → pool → scheduler → health monitor + maintenance → HTTP; shutdown is the reverse, with the DB closed last. `service_windows.go` / `service_other.go` run the same `app.Run` under the Windows SCM or plainly (systemd).

Core flow: **handlers never run backups.** API handlers (`internal/api`, chi router) and the scheduler (`internal/scheduler`, robfig/cron) only enqueue an execution row in SQLite. A persistent queue is polled by `worker.Pool`, which runs `worker.Runner` per execution: `backup/pipeline` builds the ZIP artifact (`backup/dump` for DB dumps via external `pg_dump`/`mysqldump` run without a shell by `backup/process`; `backup/files` + `backup/archive` for files), then `worker/upload` fans out to each destination independently with per-destination status and retry/backoff, then `retention` prunes. Cancel vs. shutdown are distinct: user cancel uses cause `worker.ErrCancelled`; plain context cancellation on shutdown leaves the execution `interrupted` with staging kept so `Recover` can resume it.

Other pieces:
- `internal/storage`: `Provider` interface (`Test/Upload/Stat/Delete/List`, keys use `/` relative to account root) with one subpackage per backend (`local`, `ftp`, `sftp`, `gdrive`, `objstore` for S3/R2). `netguard.go` / `scrub.go` handle SSRF-style host checks and secret scrubbing. `internal/accounts` holds multiple storage accounts per provider and builds providers via `Factory`; `internal/connections` holds database connections.
- `internal/secret`: AES-256-GCM `Box` encrypting all stored credentials with the master key (env `VAULTORY_MASTER_KEY` or `<data_dir>/master.key`, auto-created). Losing it makes stored credentials unreadable.
- `internal/database`: SQLite (WAL, foreign keys on), embedded SQL migrations in `internal/database/migrations/`; `database/dbtest` provides test DBs. Data access is explicit `database/sql` repositories (no ORM).
- `internal/events`: in-process hub feeding the SSE `/events` stream (no `WriteTimeout` on the HTTP server by design). `internal/health`: scheduled/manual DB connection health checks. `internal/domain`: shared types and stage/status enums.
- `internal/auth`: single admin, Argon2id, sessions, login rate limiter. `internal/config`: YAML + env overrides (`VAULTORY_LISTEN`, `VAULTORY_DATA_DIR`, `VAULTORY_MASTER_KEY`).
- Frontend: `web/src` (`pages/`, `components/`, `lib/api.ts`, shadcn-style `components/ui`). `web/embed.go` embeds `web/dist`; the SPA handler (`internal/api/spa.go`) serves a placeholder if the frontend wasn't built.

## Gotchas

- `web/dist/.gitkeep` is committed so `//go:embed all:dist` compiles on a clean checkout; `vite build` empties `dist`, and a Vite plugin in `vite.config.ts` restores `.gitkeep`. Don't remove either. Everything else in `web/dist` is gitignored.
- Invariants from the design: external commands run without a shell, DB passwords never go in CLI args, logs must never contain secrets.
- Platform-specific files exist for Windows vs. others (`rename_*.go`, `lock_*_test.go`, `service_*.go`); keep both variants compiling.
- `config.yaml`, `data/`, `*.db`, `master.key`, `dist-release/` are gitignored local artifacts.

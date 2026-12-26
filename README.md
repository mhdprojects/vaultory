# Vaultory

Vaultory is a self-hosted, single-binary backup tool. It backs up **PostgreSQL, MySQL and MariaDB** databases and **files/folders** into ZIP archives, then uploads them to one or more storage destinations. It comes with a web UI, built-in scheduling, retention and live execution status.

## Features

- **Backup sources:** PostgreSQL, MySQL, MariaDB (using native `pg_dump` / `mysqldump` / `mariadb-dump`) and files/folders with include/exclude rules.
- **Output:** streaming ZIP archives, validated and checksummed (SHA-256) before upload.
- **Destinations:** Local disk, FTP/FTPS, SFTP, Google Drive, AWS S3 and Cloudflare R2.
- **Multiple accounts per provider** (e.g. two Google Drive accounts, several FTP servers). Each job can upload to several destinations, with independent status and retry per destination.
- **Scheduling and execution:** cron schedules, manual runs, a persistent queue, a worker pool, exponential-backoff retries, cancellation and crash recovery (interrupted runs resume on restart).
- **Retention policies** to prune old backups on each destination: per storage account (default 7 days, `0` = keep forever; the newest backup of each job is always kept) and optionally per job (`keep last` / `keep days`, which override the account setting).
- **Database health checks**, scheduled and on demand, with history on the dashboard.
- **Live updates** in the UI via Server-Sent Events.
- **Security:** single admin account (Argon2id), credentials encrypted at rest with AES-256-GCM, loopback-only by default, external commands run without a shell and passwords never appear on command lines.
- **Single binary:** the React frontend is embedded, SQLite is pure Go (no CGO). Runs as a systemd service on Linux or a Windows service.

> **Not implemented yet:** restore, artifact encryption, TAR/TAR.GZ, notifications and incremental backups. Backups are checksummed and validated, but restoring them is a manual process for now.

## Quick start

Requirements: Go 1.25+, Node.js (for the frontend), and the database client tools you need (`pg_dump`, `mysqldump`/`mariadb-dump`) on `PATH`. Client versions must be the same as or newer than the server.

```bash
# build the frontend (embedded into the binary)
cd web && npm ci && npm run build && cd ..

# run
cp config.example.yaml config.yaml    # optional, every field has a default
go run ./cmd/vaultory -config config.yaml
```

Then open <http://127.0.0.1:8080> and create the admin account on first visit.

On first start Vaultory creates `data/` (SQLite database, `staging/`, `tmp/`) and a `master.key`. **Back up the master key separately**: without it, stored credentials cannot be decrypted.

## Configuration

See [`config.example.yaml`](config.example.yaml) for all options (listen address, public URL, data dir, worker and health settings). The environment variables `VAULTORY_LISTEN`, `VAULTORY_DATA_DIR` and `VAULTORY_MASTER_KEY` override the file.

When running behind a reverse proxy, set `server.public_url`. It is also used as the Google Drive OAuth redirect URI (`<public_url>/api/v1/oauth/gdrive/callback`).

## Development

```bash
go build ./...
go test ./...                       # backend tests
go test -tags integration ./...     # also run integration tests (need external services)

cd web
npm run dev                         # Vite dev server, proxies /api to 127.0.0.1:8080
npm test                            # frontend tests (vitest)
```

Run the Go server and `npm run dev` side by side for frontend work.

## Release builds

```bash
scripts/build.sh                    # Linux / macOS / Git Bash
powershell -ExecutionPolicy Bypass -File scripts\build.ps1   # Windows
```

This builds the frontend and cross-compiles for linux/windows on amd64/arm64 into `dist-release/`, together with a `SHA256SUMS` file.

## Deployment

Clone the repo on the server (needs `git`, `go`, and `node`/`npm`), then run the deploy script. The same command installs the service the first time and updates it afterwards:

```bash
# Linux (systemd): run as a normal user with sudo access
scripts/deploy.sh

# Windows service: run from an elevated PowerShell
powershell -ExecutionPolicy Bypass -File scripts\deploy.ps1
```

- **First run:** creates the service user/folders, a default config, installs the binary and starts the service. Then open <http://127.0.0.1:8080>, create the admin account and back up `master.key`.
- **Later runs (update):** `git pull --ff-only`, rebuild, stop, swap the binary, start. If the new version doesn't start, the previous binary is restored automatically. An unchanged version is skipped.
- **Options:** `--no-pull`, `--force`, `--skip-web` (`-NoPull`, `-Force`, `-SkipWeb` for PowerShell).

Existing config, `master.key` and data are never touched by an update.

Installation as a systemd service or Windows service, hardening notes, reverse proxy setup and backing up Vaultory itself are covered in [`docs/deployment.md`](docs/deployment.md) (written in Indonesian). The unit file is in [`deploy/vaultory.service`](deploy/vaultory.service).

## Project layout

| Path | Purpose |
|---|---|
| `cmd/vaultory` | Entry point and Windows service wrapper |
| `internal/app` | Composition root: wiring, startup and shutdown order |
| `internal/api` | HTTP API (chi) and SPA handler |
| `internal/worker`, `internal/scheduler` | Queue, worker pool, upload/retry, cron scheduling |
| `internal/backup` | Database dump, file walking, ZIP archive and pipeline |
| `internal/storage` | Storage providers (local, FTP, SFTP, Google Drive, S3/R2) |
| `internal/accounts`, `internal/connections`, `internal/jobs`, `internal/executions` | Data stores |
| `web` | React + TypeScript + Vite + Tailwind frontend |
| `docs/superpowers` | Design spec and implementation plans (Indonesian) |

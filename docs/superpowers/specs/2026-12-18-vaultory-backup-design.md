# Vaultory — Backup-first Design Spec

**Tanggal:** 2026-12-18
**Basis:** `docs/specs-teknis.md` (blueprint awal). Dokumen ini adalah spec implementasi yang **menggantikan** blueprint untuk hal yang bertentangan.
**Status:** Draft untuk review

---

## 1. Ruang lingkup

### 1.1 Dikerjakan sekarang

- Backup PostgreSQL, MySQL, MariaDB (utilitas native).
- Backup file/folder.
- Kompresi **hanya ZIP** (`archive/zip`, streaming).
- Storage destination: Local, FTP/FTPS, SFTP, Google Drive, AWS S3, Cloudflare R2.
- **Multi-account per provider**: boleh banyak akun dari provider yang sama (mis. `gdrive-kantor`, `gdrive-pribadi`, `ftp-nas`, `ftp-vps`). Setiap job memilih akun mana saja.
- Multi-destination per job, status upload independen per destination.
- **Health check database** (terjadwal + manual) dengan riwayat dan tampil di dashboard.
- Manual run, schedule (cron), antrean persisten, worker pool, retry per destination, retention, cancel, SSE.
- Auth admin tunggal, enkripsi kredensial AES-256-GCM, bind localhost.
- Service Linux (systemd) dan Windows, single binary dengan frontend ter-embed.

### 1.2 Ditunda (tidak ada kode untuk ini sekarang)

- **Restore** (database maupun file), preview arsip, endpoint restore, tabel restore.
- Enkripsi artifact (hanya kredensial yang dienkripsi). Kolom/tabel untuk artifact encryption tidak dibuat; ditambah lewat migrasi nanti.
- TAR / TAR.GZ.
- Notifikasi, incremental/differential, bandwidth throttling, object lock.

> Catatan risiko: tanpa restore, artifact belum terbukti bisa dipulihkan. Mitigasi sementara: checksum SHA-256, validasi ZIP bisa dibuka (`zip.OpenReader` + baca central directory) sebelum upload, dan verifikasi ukuran/checksum setelah upload bila provider mendukung. Restore adalah spec berikutnya.

---

## 2. Keputusan teknis

| Area | Keputusan |
|---|---|
| Module Go | `module vaultory` |
| Router | `github.com/go-chi/chi/v5` |
| Akses data | `database/sql` + repository eksplisit (tanpa ORM) |
| SQLite | `modernc.org/sqlite` (pure Go) |
| Logging | `log/slog` (JSON ke file/stdout) |
| Config | YAML (`gopkg.in/yaml.v3`) + override env |
| Scheduler | `github.com/robfig/cron/v3` |
| Driver health check | `github.com/jackc/pgx/v5/stdlib` (Postgres), `github.com/go-sql-driver/mysql` (MySQL & MariaDB) |
| Hash password | Argon2id (`golang.org/x/crypto/argon2`) |
| SFTP | `github.com/pkg/sftp` + `golang.org/x/crypto/ssh` |
| FTP/FTPS | Kandidat `github.com/secsy/goftp`; keputusan final di Plan 3 Task 1 (spike) |
| S3/R2 | AWS SDK for Go v2 (`service/s3`, `feature/s3/manager`) |
| Google Drive | `google.golang.org/api/drive/v3` + `golang.org/x/oauth2` |
| Frontend | React + TypeScript + Vite + Tailwind + shadcn/ui, ter-embed via `go:embed` |

> **Catatan FTP:** library dipilih di Plan 3 Task 1 lewat spike singkat dengan kriteria: FTPS explicit TLS, passive mode, `Rename`, `Size`, dan dukungan context/timeout. Kode lain tidak bergantung pada pilihan ini karena FTP berada di balik `storage.Provider`. Bila `goftp` gagal salah satu kriteria, cari alternatif yang lolos.

Prinsip dari blueprint yang tetap berlaku: handler tidak menjalankan backup; scheduler hanya enqueue; perintah eksternal tanpa shell; password tidak pernah di argumen CLI; log tidak memuat secret.

---

## 3. Arsitektur

```
Browser (React) ──HTTP/SSE──> chi router ──> services ──> SQLite
                                   │
        Scheduler (cron) ──enqueue──┤
        API "run now"   ──enqueue──┘
                                   ▼
                        backup_executions (status=queued)  ← antrean persisten
                                   ▼
                          Worker pool (N goroutine)
                                   ▼
        Pipeline: [Source: dump | files] → ZIP → SHA-256 → validate
                                   ▼
              Uploader: tiap destination (paralel, independen)
                                   ▼
            storage.Provider (local/ftp/sftp/gdrive/s3/r2) dari storage_accounts
```

### 3.1 Struktur direktori

```
vaultory/
├── cmd/vaultory/main.go
├── internal/
│   ├── app/                 # bootstrap & wiring
│   ├── config/
│   ├── database/            # sqlite.go, migrations/*.sql
│   ├── secret/              # master key + AES-GCM box
│   ├── auth/                # password, store, service, ratelimit
│   ├── api/                 # chi router, middleware, handlers, envelope
│   ├── domain/              # tipe & konstanta bersama (status, stage, job types)
│   ├── connections/         # CRUD database_connections
│   ├── health/              # health check database + scheduler health
│   ├── accounts/            # CRUD storage_accounts (multi-akun) + factory provider
│   ├── jobs/                # CRUD backup_jobs
│   ├── executions/          # repo eksekusi, state machine, logs
│   ├── backup/
│   │   ├── process/         # runner exec tanpa shell
│   │   ├── archive/         # zip writer streaming + checksum
│   │   ├── files/           # walker + include/exclude
│   │   ├── dump/            # postgres, mysql, mariadb
│   │   └── pipeline/        # orkestrasi satu eksekusi
│   ├── storage/             # interface Provider + provider/{local,ftp,sftp,gdrive,s3}
│   ├── worker/              # pool, claim, retry, recovery
│   ├── scheduler/           # cron → enqueue
│   ├── retention/
│   ├── events/              # SSE hub
│   └── platform/            # service_linux.go, service_windows.go
├── web/                     # React app
└── docs/
```

---

## 4. Model data (SQLite)

Aturan: PK `TEXT` (UUID v4), waktu UTC disimpan sebagai `TEXT` RFC3339, `PRAGMA foreign_keys=ON`, `busy_timeout=5000`, WAL.

Perubahan dari blueprint: `backup_schedules` dilebur ke `backup_jobs`; `backup_sources` diganti konfigurasi file di dalam job; `storage_destinations` diganti **`storage_accounts`** (mendukung banyak akun); ditambah **`health_checks`**.

```sql
users(id, username UNIQUE, password_hash, created_at)
sessions(id, user_id→users, token_hash UNIQUE, expires_at, created_at)
settings(key PK, value)

database_connections(
  id, name UNIQUE, db_type CHECK IN('postgres','mysql','mariadb'),
  host, port, username, password_enc, database_name,
  tls_mode,                      -- disable|require|verify-full (arti per tipe dijelaskan di §6)
  tool_dir,                      -- folder utilitas native, kosong = PATH
  health_enabled INTEGER DEFAULT 1,
  health_interval_seconds INTEGER DEFAULT 300,
  created_at, updated_at)

health_checks(
  id, connection_id→database_connections ON DELETE CASCADE,
  status CHECK IN('healthy','degraded','unhealthy'),
  latency_ms, server_version, tool_version, message,
  checked_at)

storage_accounts(
  id, name UNIQUE, provider CHECK IN('local','ftp','sftp','gdrive','s3','r2'),
  config_json,                   -- non-rahasia (host, port, bucket, region, base path)
  secrets_enc,                   -- JSON rahasia terenkripsi (password, key, token)
  created_at, updated_at, last_test_at, last_test_ok, last_test_message)

backup_jobs(
  id, name UNIQUE, description, job_type CHECK IN('database','files'),
  connection_id→database_connections NULL,    -- wajib bila job_type=database
  files_config_json,                          -- wajib bila job_type=files
  zip_level INTEGER DEFAULT 6,                -- 0 = store, 1..9 deflate
  schedule_cron, timezone DEFAULT 'UTC',      -- schedule_cron NULL = manual only
  allow_overlap INTEGER DEFAULT 0,
  retention_keep_last INTEGER, retention_keep_days INTEGER,  -- NULL = tidak dibatasi
  enabled INTEGER DEFAULT 1, created_at, updated_at)

backup_job_destinations(
  job_id→backup_jobs ON DELETE CASCADE,
  account_id→storage_accounts ON DELETE RESTRICT,
  remote_dir,                    -- subfolder di akun tsb, mis. "db-a"
  PRIMARY KEY(job_id, account_id))

backup_executions(
  id, job_id→backup_jobs, trigger_type CHECK IN('manual','schedule','retry'),
  status CHECK IN('queued','running','succeeded','partial','failed','cancelled','interrupted'),
  stage CHECK IN('','dumping','archiving','validating','uploading'),
  attempt INTEGER DEFAULT 1,
  queued_at, started_at, finished_at, error_message,
  files_count, bytes_processed)

backup_artifacts(
  id, execution_id UNIQUE→backup_executions, file_name, size_bytes, sha256,
  staging_path,                  -- NULL setelah dibersihkan
  created_at)

execution_destinations(
  id, execution_id→backup_executions, account_id→storage_accounts,
  object_key, status CHECK IN('pending','uploading','succeeded','failed','skipped'),
  attempts INTEGER DEFAULT 0, next_retry_at, bytes_uploaded,
  error_message, started_at, finished_at, deleted_at,   -- deleted_at diisi oleh retention
  UNIQUE(execution_id, account_id))

backup_logs(id, execution_id→backup_executions ON DELETE CASCADE, ts, level, stage, message)
schema_migrations(version PK, applied_at)
```

Satu eksekusi = **satu artifact** (satu ZIP). Job database menghasilkan ZIP berisi satu entry dump; job file menghasilkan ZIP berisi pohon file.

Object key: `<remote_dir>/<job-name-slug>/<yyyyMMdd-HHmmss>-<jobname-slug>.zip`.

---

## 5. State machine eksekusi

`status` (hasil/siklus hidup) dan `stage` (langkah aktif) **dipisah**.

```
queued ──claim──> running ──┬─ semua upload ok ───────────> succeeded
   ▲                        ├─ sebagian ok, sisanya habis retry ─> partial
   │                        ├─ dump/zip gagal atau semua upload gagal ─> failed
   │                        ├─ cancel ─> cancelled
   └─ startup recovery ─────┴─ proses mati ─> interrupted
```

- Transisi valid didefinisikan satu tempat (`domain.CanTransition`) dan diuji.
- `running` dengan `stage=uploading` tetap `running` selama masih ada destination `pending`/`uploading`/retry terjadwal.
- Kegagalan **pembuatan artifact** tidak di-retry otomatis dengan dump ulang lebih dari `retry_attempts`; kegagalan **upload** hanya mengulang destination yang gagal, memakai artifact di staging.
- Staging artifact dihapus saat semua destination final (`succeeded`/`failed` habis retry) dan eksekusi bukan `running`; bila ada destination gagal habis retry, artifact **tetap disimpan** sampai ada aksi "retry upload" manual atau retensi staging (default 7 hari) lewat.
- Startup recovery: eksekusi `running` → `interrupted`. Jika artifact valid ada di staging dan masih ada destination `pending`/`failed`, buat eksekusi retry-upload (tanpa dump ulang). Selain itu tandai selesai `interrupted`; dump **tidak** dijalankan ulang otomatis.

---

## 6. Backup engine

### 6.1 Proses eksternal
Semua lewat `process.Run(ctx, Spec, stdout)` — `exec.CommandContext`, tanpa shell, `Env` eksplisit, stderr dibatasi 64 KiB dan di-redact, `WaitDelay` agar cancel pasti mematikan proses. Windows: child di Job Object ditunda ke Plan 5 (hardening); sementara `cmd.Cancel` mem-`Kill` proses.

### 6.2 Dump (stdout di-stream langsung ke entry ZIP, tanpa file dump sementara)

| Tipe | Utilitas | Argumen | Kredensial |
|---|---|---|---|
| postgres | `pg_dump` | `-h H -p P -U U -d DB -Fc --no-password` | file `PGPASSFILE` temp 0600 (+ `PGSSLMODE`) |
| mysql | `mysqldump` | `--defaults-extra-file=F --single-transaction --routines --triggers --events DB` | option file temp 0600 |
| mariadb | `mariadb-dump` | sama dengan mysql | option file temp 0600 |

Entry ZIP: `<db>.dump` (postgres) atau `<db>.sql`. Artifact dianggap gagal bila exit code ≠ 0 atau entry berukuran 0.
Pemetaan `tls_mode`: Postgres → `PGSSLMODE` (`disable`/`require`/`verify-full`); MySQL/MariaDB → `ssl-mode=DISABLED|REQUIRED|VERIFY_IDENTITY` pada option file (mysqldump) atau `ssl=...` untuk mariadb-dump.
Catatan: `pg_dump` harus berversi ≥ versi server; dicek oleh health check (§7).

### 6.3 File/folder
`files_config_json`:
```json
{
  "paths": ["/var/www/app", "D:\\Documents"],
  "include": [], "exclude": [".git/", "node_modules/", "*.tmp"],
  "include_hidden": true,
  "symlinks": "skip",
  "fail_on_read_error": false
}
```
- Aturan exclude: pola berakhiran `/` = nama direktori di kedalaman mana pun; pola tanpa `/` dicocokkan ke nama file; pola dengan `/` dicocokkan ke path relatif. `include` kosong = semua.
- Symlink: `skip` (default) atau `follow` (hanya symlink ke **file**; symlink ke direktori dilewati untuk mencegah loop).
- Setiap root masuk ZIP di bawah prefix `<index>-<basename>/` supaya tidak bentrok.
- File yang tidak terbaca dicatat ke `backup_logs` (warning) dan dihitung; eksekusi gagal hanya bila `fail_on_read_error=true`.
- ZIP mencatat mtime dan mode; tidak ada klaim konsistensi snapshot (lihat catatan blueprint).

### 6.4 ZIP
Streaming, ditulis ke `<staging>/<nama>.zip.partial`, di-rename saat `Close()` sukses. Level dari `zip_level` (0 = `Store`). Path entry memakai `/` dan ditolak bila berisi `..` atau absolut. Setelah `Close()`: hitung SHA-256 dan validasi ZIP bisa dibuka.

---

## 7. Health check database

**Tujuan:** tahu lebih awal bahwa sebuah job akan gagal (DB mati, kredensial salah, utilitas hilang/tidak kompatibel).

Satu pengecekan (`health.Check`) menjalankan berurutan dan berhenti di kegagalan pertama yang fatal:

1. **Utilitas native**: temukan executable (`tool_dir` atau PATH), jalankan `--version`, parse versi. Hilang → `unhealthy`.
2. **Konektivitas + autentikasi**: buka koneksi dengan driver Go (pgx / mysql), timeout 10 dtk, `SELECT 1`. Gagal → `unhealthy`.
3. **Versi server**: `SHOW server_version` (PG) / `SELECT VERSION()`.
4. **Kompatibilitas**: PG: major `pg_dump` ≥ major server, kalau kurang → `degraded` dengan pesan jelas. MySQL/MariaDB: dump tool tipe sesuai (mysqldump terhadap server MariaDB atau sebaliknya → `degraded`).
5. **Latensi** dicatat (`ms` untuk langkah 2).

Hasil: `healthy` | `degraded` (bisa backup tapi ada peringatan) | `unhealthy`.

Eksekusi:
- Terjadwal per koneksi (`health_interval_seconds`, default 300, min 30) oleh `health.Scheduler` (goroutine + ticker, concurrency dibatasi 4).
- Manual: `POST /api/v1/database-connections/{id}/health-check` (sinkron, timeout 20 dtk).
- Disimpan ke `health_checks`; riwayat dipangkas > 7 hari atau > 500 baris per koneksi.
- Dashboard: status terbaru per koneksi + tren latensi + uptime 24 jam.
- **Gate eksekusi**: sebelum dump, pipeline menjalankan check ringan; `unhealthy` → eksekusi `failed` cepat dengan pesan jelas (bukan menunggu timeout dump).
- Event SSE `health.changed` hanya saat status berubah.

---

## 8. Storage & multi-account

### 8.1 Interface
```go
type Provider interface {
    Test(ctx context.Context) error
    Upload(ctx context.Context, key string, r io.Reader, size int64) error
    Delete(ctx context.Context, key string) error
    List(ctx context.Context, prefix string) ([]Object, error)
}
type Object struct{ Key string; Size int64; ModTime time.Time }
```
`Download` tidak ada karena restore ditunda; ditambahkan bersama restore.

### 8.2 Akun
- `storage_accounts` menyimpan **banyak** akun per provider; `name` unik. Contoh: `gdrive-1`, `gdrive-2`, `ftp-nas`.
- `config_json` (non-rahasia) dan `secrets_enc` (rahasia, AES-GCM) dipisah. API **tidak pernah** mengembalikan rahasia; update boleh mengosongkan field rahasia = tidak diubah.
- `accounts.Factory.Build(ctx, account) (storage.Provider, error)` membangun provider dari akun. Registry berbasis `map[provider]Builder`; tidak ada singleton per provider, sehingga dua akun GDrive punya token terpisah.
- Job → destination: `backup_job_destinations(job_id, account_id, remote_dir)`. Database A bisa ke `gdrive-1`, database B ke `gdrive-2`, tanpa batasan.
- Akun tidak bisa dihapus bila dipakai job (`ON DELETE RESTRICT`; API mengembalikan 409 + daftar job).

### 8.3 Konfigurasi per provider

| Provider | `config_json` | `secrets_enc` |
|---|---|---|
| local | `base_path` | — |
| ftp | `host,port,username,remote_dir,tls_mode(none/explicit/implicit),passive` | `password` |
| sftp | `host,port,username,remote_dir,auth(password/key),host_key_fingerprint` | `password` atau `private_key`+`passphrase` |
| gdrive | `client_id,folder_name` (default `Vaultory`) | `client_secret`, `refresh_token` |
| s3 | `region,bucket,endpoint?,prefix` | `access_key,secret_key` |
| r2 | `account_id/endpoint,bucket,prefix` | `access_key,secret_key` |

- **SFTP**: verifikasi host key wajib. Pertama kali: tombol "Test" mengembalikan fingerprint untuk dikonfirmasi user lalu disimpan; tanpa fingerprint tersimpan, upload ditolak.
- **GDrive**: OAuth per akun (tiap akun punya `client_id`/`client_secret` sendiri atau berbagi, user yang menentukan). Scope `drive.file` hanya melihat berkas buatan aplikasi, sehingga akun memakai `folder_name` (folder top-level yang dibuat aplikasi), bukan `folder_id`. Callback `GET /api/v1/oauth/gdrive/callback` bersifat publik (cookie SameSite=Strict tidak terkirim pada redirect lintas-situs) dan dilindungi `state` acak sekali-pakai (TTL 10 menit); butuh `server.public_url`. Catatan UI: aplikasi OAuth berstatus "Testing" membuat refresh token kedaluwarsa 7 hari.
- **Local**: path dinormalisasi; key tidak boleh keluar dari `base_path`. Tulis ke `.partial` lalu rename.
- **FTP/SFTP**: unggah ke nama `.partial`, lalu rename.
- Interface `storage.Provider` = `Test, Upload, Stat, Delete, List`; `Stat` dipakai verifikasi ukuran setelah upload. S3/R2 berada di paket `internal/storage/objstore`.
- **S3/R2**: `manager.Uploader` (multipart otomatis). R2 memakai endpoint `https://<account>.r2.cloudflarestorage.com`, region `auto`.

### 8.4 Upload & retry
- Tiap destination = baris `execution_destinations` dengan status sendiri; diunggah paralel (maks 3 per eksekusi), masing-masing membuka file artifact sendiri.
- Retry per destination: backoff eksponensial + jitter (`30s`, maks `900s`, `retry_attempts=3`), memakai `next_retry_at`.
- Verifikasi setelah upload: S3/R2 cek `ContentLength` via `HeadObject`; local cek ukuran; SFTP/FTP cek ukuran; GDrive cek `size` & `md5Checksum`.

---

## 9. Retention

Dievaluasi **per job per destination** setelah eksekusi selesai dan sekali per hari.
- `keep_last N`: simpan N objek sukses terbaru di destination itu.
- `keep_days D`: hapus yang lebih tua dari D hari.
- Digabung: objek dihapus bila melanggar salah satu kebijakan yang diset, **kecuali** objek sukses terbaru milik job itu di destination yang sama (selalu dilindungi, sehingga tiap destination minimal menyimpan satu salinan).
- Dry-run: `GET /api/v1/backup-jobs/{id}/retention-preview` mengembalikan daftar yang akan dihapus.
- Penghapusan dicatat di `backup_logs` (level `info`, stage `retention`) dan `execution_destinations.deleted_at`.

---

## 10. Penjadwalan & worker

- `robfig/cron/v3` dengan `cron.WithLocation(tz)` per job (parser standar 5 field).
- Callback hanya memanggil `executions.Enqueue(jobID, "schedule")`.
- Overlap: `allow_overlap=0` → jika ada eksekusi `queued`/`running` untuk job yang sama, enqueue dilewati dan dicatat log.
- Missed run: saat startup, bila `now` sudah melewati jadwal terakhir yang seharusnya jalan dan tidak ada eksekusi sejak itu, enqueue **satu** eksekusi catch-up (kebijakan default; bisa diubah di settings `missed_run_policy=skip|run_once`).
- DST: mengikuti perilaku `robfig/cron` (jadwal yang jatuh di jam yang hilang dijalankan pada jam berikutnya; jam ganda dijalankan sekali). Didokumentasikan di UI.
- Worker: N goroutine (`max_concurrent_jobs`, default 2). Claim atomik: `UPDATE backup_executions SET status='running' ... WHERE id=(SELECT id ... WHERE status='queued' ORDER BY queued_at LIMIT 1) RETURNING id`. Context dibatalkan oleh `POST /executions/{id}/cancel` melalui peta `executionID → cancelFunc`.
- Graceful shutdown: berhenti claim, beri waktu 30 dtk, lalu cancel; sisa `running` diurus recovery saat start berikutnya.

---

## 11. Keamanan

- Master key 32 byte: dari env `VAULTORY_MASTER_KEY` (base64) atau file `master.key` (dibuat otomatis, 0600 di Linux; di Windows ACL diwariskan dari `DataDir`). **Peringatan pemulihan** ditampilkan saat setup.
- Format rahasia terenkripsi: `v1:` + base64(nonce‖ciphertext), nonce acak 12 byte per enkripsi.
- Password admin: Argon2id (m=64MiB, t=3, p=2). Session token 32 byte acak, hanya hash SHA-256 yang disimpan; TTL 12 jam; cookie `HttpOnly; SameSite=Strict; Secure` (Secure bila request via TLS / `X-Forwarded-Proto=https`).
- CSRF: semua metode non-GET wajib header `X-Vaultory-CSRF: 1` (tidak bisa dikirim lintas-origin tanpa preflight) + SameSite=Strict.
- Rate limit login: 5 gagal / 15 menit / IP, lalu 429.
- Listen default `127.0.0.1:8080`; peringatan log bila non-loopback.
- Redaksi: semua string rahasia yang dipakai untuk satu proses dimasukkan ke `Spec.Redact` sehingga stderr/log bersih.
- Endpoint SSRF: host FTP/SFTP/S3 diizinkan ke jaringan privat (self-hosted), tetapi memblokir link-local metadata (`169.254.0.0/16`) dan `0.0.0.0`.

---

## 12. API (`/api/v1`)

Envelope: `{"data": ..., "error": null, "request_id": "..."}` atau `{"data": null, "error": {"code": "...", "message": "..."}}`. Semua endpoint kecuali `health` dan `auth/*` butuh sesi.

| Area | Endpoint |
|---|---|
| Sistem | `GET /health` (publik) |
| Auth | `GET /auth/status`, `POST /auth/setup`, `POST /auth/login`, `POST /auth/logout`, `GET /auth/me` |
| Dashboard | `GET /dashboard` |
| DB connections | `GET/POST /connections`, `GET/PUT/DELETE /connections/{id}`, `POST /connections/test` (belum disimpan), `POST /connections/{id}/health-check`, `GET /connections/{id}/health?limit=` |
| Storage accounts | `GET/POST /storage-accounts`, `GET/PUT/DELETE /storage-accounts/{id}`, `POST /storage-accounts/{id}/test`, `POST /storage-accounts/test`, `POST /storage-accounts/sftp-hostkey` |
| OAuth GDrive | `POST /storage-accounts/{id}/gdrive/authorize` → URL, `GET /oauth/gdrive/callback` |
| Jobs | `GET/POST /jobs`, `GET/PUT/DELETE /jobs/{id}`, `POST /jobs/{id}/run`, `GET /jobs/{id}/retention-preview`, `POST /jobs/{id}/retention-apply` |
| Executions | `GET /executions`, `GET /executions/{id}` (+destinations, logs), `POST /executions/{id}/cancel`, `POST /executions/{id}/retry-upload` |
| Artifacts | `GET /artifacts` (daftar saja; tanpa restore) |
| Realtime | `GET /events` (SSE: `execution.updated`, `destination.updated`, `health.changed`) |

Daftar eksekusi memakai `?limit=&before=<id>` (keyset). Kesalahan validasi → 422 `validation` (body JSON rusak → 400 `bad_request`); konflik → 409 (`name_taken`, `in_use` dengan `details.jobs`, `busy`, `overlap`, `no_artifact`, `invalid_state`). Envelope error boleh memuat `details`.

---

## 13. Frontend (ringkas)

Menu: Dashboard, Database Connections (status health + riwayat), Storage Accounts (daftar multi-akun per provider, tombol Test), Backup Jobs (wizard: umum → sumber → ZIP → destinasi (pilih akun + remote dir) → jadwal → retensi → review), Executions (detail live via SSE, progress per destination), Settings. Progress tidak dikarang: ukuran total tidak diketahui → indikator indeterminate + nama stage.

---

## 14. Pengujian

- **Unit**: config, migrasi, secret box, password, rate limit, include/exclude, ZIP+checksum, builder argumen dump, parser versi tool, aturan kompatibilitas health, state machine, retention, cron/overlap, object key, path traversal local provider.
- **Integrasi** (build tag `integration`, butuh layanan): PG/MySQL/MariaDB (dump benar-benar jalan; via Docker), SFTP (`atmoz/sftp`), FTP, S3 (MinIO), local. GDrive: tes manual terdokumentasi.
- **Recovery**: proses dimatikan di tengah dump / upload, destination mati, disk penuh, kredensial salah.

---

## 15. Kriteria penerimaan (backup-only)

| # | Kriteria |
|---|---|
| 1 | Login admin pertama via setup; tanpa kredensial default |
| 2 | Tambah ≥2 akun dari provider yang sama (mis. 2 GDrive, 2 FTP) dengan nama berbeda |
| 3 | Job DB-A → `gdrive-1`, job DB-B → `gdrive-2` berjalan dan file tiba di akun yang benar |
| 4 | Backup PostgreSQL, MySQL, MariaDB menghasilkan ZIP berisi dump non-kosong |
| 5 | Backup folder menghasilkan ZIP dengan exclude yang berlaku |
| 6 | Health check: DB mati / password salah / utilitas hilang / versi tidak kompatibel terdeteksi dan tampil di dashboard |
| 7 | Satu destination gagal → status `partial`, destination lain tetap `succeeded`, retry hanya yang gagal tanpa dump ulang |
| 8 | Jadwal cron memicu eksekusi; overlap dicegah |
| 9 | Restart saat `running` → `interrupted`, tanpa dump ulang otomatis |
| 10 | Retention keep-last/keep-days bekerja per destination dengan dry-run |
| 11 | Secret tidak ada plaintext di SQLite, log, atau respons API |
| 12 | Berjalan sebagai systemd service dan Windows Service |

---

## 16. Pecahan rencana implementasi

| Plan | Hasil yang bisa diuji sendiri |
|---|---|
| **1 — Foundation** | Server jalan: config, SQLite+migrasi, master key & secret box, setup/login/logout, `/health` |
| **2 — Backup engine** | Pipeline lokal: dump/files → ZIP → SHA-256, plus health check database (tanpa HTTP) |
| **3 — Storage accounts** | Interface provider, CRUD multi-akun, local/SFTP/FTP/S3/R2/GDrive |
| **4a — Data layer** | State machine, settings, CRUD koneksi & job, antrean persisten + klaim atomik, artifact/destinasi/log, retention per destinasi |
| **4b — Execution runtime** | Runner (health gate, build, upload paralel + retry), pool, recovery, maintenance, scheduler (missed-run), health monitor, event hub |
| **4c — API & wiring** | Endpoint koneksi/job/eksekusi/artifact/dashboard/SSE, `app.Run` + graceful shutdown, tes end-to-end |
| **5 — Frontend & service** | UI React ter-embed, service Linux/Windows, build & rilis, checklist penerimaan |

File plan: `docs/superpowers/plans/2026-12-18-plan-1-foundation.md`, `plan-2-backup-engine`, `plan-3-storage-accounts`, `plan-4a-data-layer`, `plan-4b-execution-runtime`, `plan-4c-api-wiring`, `plan-5-frontend-service`.

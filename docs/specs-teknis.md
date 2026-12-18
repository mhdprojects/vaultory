# Vaultory

## Technical Documentation --- Self-hosted Backup Management System

**Project name:** Vaultory\
**Repository / binary name:** `vaultory`\
**Executable:** `vaultory` (Linux), `vaultory.exe` (Windows)\
**Document type:** Technical Blueprint\
**Status:** Initial architecture and implementation specification\
**Target platforms:** Linux and Windows

------------------------------------------------------------------------

## 1. Project Overview

Vaultory is a self-hosted backup management application built with Go.
It provides a browser-based UI for configuring, scheduling, executing,
monitoring, and restoring database and file backups.

The application runs as a standalone service on Linux or Windows. It
uses SQLite for application configuration, encrypted credentials, job
definitions, execution history, and backup metadata.

### 1.1 Goals

-   Back up PostgreSQL, MySQL, and MariaDB databases.
-   Back up individual files and folders.
-   Compress backup artifacts into ZIP or TAR.GZ archives.
-   Send backups to user-selected storage destinations.
-   Run backups manually or on a schedule.
-   Support multiple destinations for one backup job.
-   Monitor execution and upload status.
-   Restore database and file backups.
-   Run as a Linux systemd service or Windows service.
-   Keep the application deployable as a single Go binary with embedded
    frontend assets.

### 1.2 Non-goals for the first release

-   Multi-tenant SaaS operation.
-   Centralized fleet management across many Vaultory installations.
-   Continuous database replication or point-in-time recovery.
-   Block-level disk imaging.
-   Distributed worker nodes.
-   Incremental and differential backup in the MVP.

### 1.3 Product principles

1.  **Self-hosted:** data and credentials remain under the operator's
    control.
2.  **Modular:** backup engines and storage providers are independent.
3.  **Recoverable:** restore is a first-class workflow, not an
    afterthought.
4.  **Observable:** every execution and every destination has its own
    status.
5.  **Safe by default:** credentials are encrypted, commands are
    executed without a shell, and the UI binds to localhost by default.

------------------------------------------------------------------------

## 2. Supported Sources and Destinations

### 2.1 Database sources

  -----------------------------------------------------------------------
  Database          Backup utility    Recommended       Restore utility
                                      formats           
  ----------------- ----------------- ----------------- -----------------
  PostgreSQL        `pg_dump`,        Custom (`.dump`), `pg_restore`,
                    `pg_dumpall`      SQL               `psql`

  MySQL             `mysqldump`       SQL               `mysql`

  MariaDB           `mariadb-dump`    SQL               `mariadb`
  -----------------------------------------------------------------------

The application should allow the operator to configure the executable
path when the utility is not available in `PATH`.

**Important:** database client utilities are external prerequisites.
Vaultory does not bundle PostgreSQL, MySQL, or MariaDB server binaries.

### 2.2 File and folder sources

Support multiple paths per job, including:

-   Linux absolute paths, such as `/var/www/app` and `/etc/nginx`.
-   Windows absolute paths, such as `C:\Projects\App` and
    `D:\Documents`.
-   Include and exclude patterns.
-   Hidden files, configurable per source.
-   Symbolic links, with explicit policies to skip, preserve, or follow.
-   Optional preservation of file permissions and timestamps where
    supported.

Default exclusions should be conservative and editable. Example:

``` text
.git/
node_modules/
vendor/
.cache/
*.tmp
*.log
```

Do not silently exclude user data. Show the effective include/exclude
rules before a job is saved.

### 2.3 Storage destinations

  -----------------------------------------------------------------------
  Provider                            Configuration
  ----------------------------------- -----------------------------------
  Local filesystem                    Base path, directory permissions

  FTP / FTPS                          Host, port, username, password,
                                      remote directory, TLS mode

  SFTP                                Host, port, username, password or
                                      private key, host-key verification,
                                      remote directory

  Google Drive                        OAuth client configuration, OAuth
                                      tokens, target folder

  AWS S3                              Region, bucket, access key, secret
                                      key, optional endpoint

  Cloudflare R2                       Account endpoint, bucket, access
                                      key, secret key
  -----------------------------------------------------------------------

The UI must allow a user to select one or more destinations for a backup
job.

------------------------------------------------------------------------

## 3. Recommended Technology Stack

  -----------------------------------------------------------------------
  Layer                               Technology
  ----------------------------------- -----------------------------------
  Backend language                    Go

  HTTP router                         Chi

  Frontend                            React + TypeScript

  Frontend build                      Vite

  UI components                       shadcn/ui

  CSS                                 Tailwind CSS

  Application database                SQLite

  Data access                         GORM or `database/sql` with
                                      explicit repositories

  SQLite driver                       Pure-Go driver such as
                                      `modernc.org/sqlite`

  Scheduler                           `robfig/cron`

  Logging                             `zerolog` or Go `slog`

  Validation                          `go-playground/validator`

  SFTP                                `github.com/pkg/sftp`

  S3 and R2                           AWS SDK for Go v2

  Google Drive                        Google Drive API client

  Compression                         Go standard library (`archive/zip`,
                                      `archive/tar`, `compress/gzip`)

  Encryption                          Go `crypto` package, AES-256-GCM

  Password hashing                    Argon2id

  Realtime updates                    Server-Sent Events (SSE)
  -----------------------------------------------------------------------

Pin dependency versions and review security advisories during releases.
Avoid depending on an ORM for operations that require precise
transaction, locking, or migration behavior.

------------------------------------------------------------------------

## 4. High-level Architecture

``` mermaid
flowchart TB
    Browser[Browser UI<br/>React + TypeScript]
    API[HTTP API<br/>Chi Router]
    Core[Application Core]
    Scheduler[Scheduler]
    Queue[Persistent Job Queue]
    Workers[Worker Pool]
    DB[SQLite<br/>Config, Secrets, Jobs, History]
    Backup[Backup Engines<br/>Database / Files]
    Archive[Compression / Encryption / Checksum]
    Storage[Storage Provider Interface]
    Destinations[Local / FTP / SFTP / Google Drive / S3 / R2]
    Restore[Restore Engine]

    Browser <--> API
    API <--> Core
    Core <--> DB
    Scheduler --> Queue
    Core --> Queue
    Queue --> Workers
    Workers --> Backup
    Backup --> Archive
    Archive --> Storage
    Storage --> Destinations
    Restore <--> Storage
    Restore <--> Workers
    Restore <--> DB
```

### 4.1 Architectural rules

-   HTTP handlers must not execute backup operations directly.
-   Handlers validate requests and create execution records or queue
    commands.
-   Scheduler callbacks enqueue work; they do not perform long-running
    backup operations.
-   Workers execute jobs with context cancellation and bounded
    concurrency.
-   Backup source implementations must not depend on a specific storage
    provider.
-   Storage providers must implement a common interface.
-   All long-running operations must emit structured progress events and
    persist state transitions.
-   SQLite writes should be short and transactional.

### 4.2 Single-node operation

The initial product is a single-node application. One Vaultory instance
manages sources accessible from the host on which it runs. It is not a
remote agent controller in the MVP.

------------------------------------------------------------------------

## 5. Core Modules

### 5.1 Dashboard

Display:

-   Total backup jobs.
-   Enabled and disabled jobs.
-   Successful, failed, running, and pending executions.
-   Total artifact size tracked by Vaultory.
-   Last backup time.
-   Next scheduled execution.
-   Recent execution history.
-   Destination health and last upload status.

Storage usage should be labeled carefully: for remote providers,
Vaultory may know only the size of artifacts it manages, not the total
bucket or account usage.

### 5.2 Database connection management

Each database connection should store:

-   Display name.
-   Database type.
-   Host and port.
-   Username.
-   Encrypted password or credential reference.
-   Database name, if applicable.
-   TLS/SSL options.
-   Native utility executable path.
-   Optional extra connection settings.

Provide a **Test Connection** action. Test both network/database
connectivity and availability of the relevant native backup utility.

For PostgreSQL, distinguish between: - A single database backup using
`pg_dump`. - A cluster-wide logical export using `pg_dumpall`.

Do not imply that `pg_dumpall` produces a PostgreSQL custom-format
archive; it produces SQL text.

### 5.3 Database backup engine

Use native utilities rather than implementing database dump formats in
Go.

Recommended PostgreSQL command:

``` bash
pg_dump -h HOST -p PORT -U USER -d DATABASE -Fc -f backup.dump
```

Recommended MySQL command:

``` bash
mysqldump \
  --host=HOST \
  --port=3306 \
  --user=USER \
  --single-transaction \
  --routines \
  --triggers \
  --events \
  DATABASE
```

Recommended MariaDB command:

``` bash
mariadb-dump \
  --host=HOST \
  --port=3306 \
  --user=USER \
  --single-transaction \
  --routines \
  --triggers \
  --events \
  DATABASE
```

Implementation requirements:

-   Use `exec.CommandContext`; do not invoke a shell or concatenate user
    input into a command string.
-   Pass arguments as a slice.
-   Never put passwords in command-line arguments.
-   Prefer protected temporary option files or supported credential
    mechanisms.
-   Set restrictive permissions on temporary credential files and remove
    them after use.
-   Capture stdout and stderr without leaking secrets.
-   Record executable version and exit status.
-   Support cancellation and process termination.
-   Validate that the resulting artifact exists and is non-empty.
-   Allow utility-specific options through an allowlisted configuration,
    not arbitrary shell text.

For large dumps, stream stdout directly into a temporary artifact file
where appropriate. Avoid holding the full dump in memory.

**Consistency notes:** - MySQL/MariaDB `--single-transaction` provides a
consistent snapshot for transactional tables such as InnoDB; it does not
guarantee consistency for non-transactional tables. - PostgreSQL
`pg_dump` creates a transactionally consistent logical dump. - A
database dump and a separate filesystem archive are not automatically a
single consistent snapshot. Applications that need cross-resource
consistency require a maintenance hook, database snapshot, or filesystem
snapshot strategy.

### 5.4 File and folder backup engine

Responsibilities:

-   Walk configured source paths.
-   Apply include/exclude rules.
-   Handle symlinks according to explicit policy.
-   Preserve relative directory structure.
-   Record file count and total bytes where feasible.
-   Stream files into an archive.
-   Detect read errors and report skipped or failed files.
-   Avoid following symlinks outside configured source roots unless
    explicitly permitted.

Archive formats:

  Format   Recommended use
  -------- -----------------------------------------------
  ZIP      Broad compatibility, Windows-friendly
  TAR.GZ   Efficient directory packaging, Linux-friendly
  TAR      Archive without compression

Do not load entire files into RAM. Stream file contents into the archive
writer.

### 5.5 Compression, encryption, and checksum

Recommended pipeline:

``` text
Source
  -> Database dump or file collection
  -> Archive / compression
  -> Optional encryption
  -> SHA-256 checksum
  -> Upload to destinations
```

For database-native custom dumps, do not wrap them in another archive
unless the user explicitly chooses that behavior.

Encryption requirements:

-   Use AES-256-GCM with a unique nonce per artifact.
-   Store encryption metadata with the artifact.
-   Keep encryption keys separate from the SQLite database.
-   Do not reuse a nonce with the same key.
-   Support key rotation planning.
-   Make restore impossible without the required key; explain this
    clearly in the UI.
-   Do not delete plaintext temporary files until encryption and
    artifact validation succeed.

### 5.6 Storage provider interface

All storage providers should implement a common contract. A practical
interface may look like:

``` go
type StorageProvider interface {
    TestConnection(ctx context.Context) error

    Upload(
        ctx context.Context,
        source io.Reader,
        objectKey string,
        size int64,
    ) error

    Download(
        ctx context.Context,
        objectKey string,
        destination io.Writer,
    ) error

    Delete(ctx context.Context, objectKey string) error

    List(
        ctx context.Context,
        prefix string,
    ) ([]StorageObject, error)
}
```

Define `StorageObject` in the storage domain package. Add optional
capability interfaces for features such as multipart upload, server-side
copy, object lock, and remote checksum. Do not force every provider to
implement capabilities it does not support.

#### Provider-specific notes

**Local** - Resolve and validate destination paths. - Prevent path
traversal. - Write to a temporary filename, then atomically rename when
the filesystem supports it. - Check available disk space where
practical.

**FTP / FTPS** - Prefer FTPS over plain FTP where supported. - Document
that plain FTP does not protect credentials or data in transit. - Use
passive mode when required by network topology. - Upload to a temporary
remote name and rename after successful transfer if supported.

**SFTP** - Verify the server host key. - Do not disable host-key
verification by default. - Support password and private-key
authentication. - Restrict private-key file permissions.

**Google Drive** - Use OAuth 2.0 with the minimum required scope. -
Persist refresh tokens encrypted. - Allow selection of a target
folder. - Handle resumable uploads for large files. - Respect API quotas
and retry guidance.

**AWS S3** - Use AWS SDK for Go v2. - Support multipart upload. -
Support region and optional custom endpoint. - Use least-privilege IAM
credentials where possible.

**Cloudflare R2** - Use the S3-compatible API through AWS SDK for Go
v2. - Configure the account-specific endpoint. - Keep R2 credentials
separate from AWS credentials. - Test multipart behavior and checksum
support against the selected endpoint.

### 5.7 Multi-destination behavior

One job may target multiple destinations. Each destination upload must
have an independent state.

Example:

``` text
Execution: Production PostgreSQL
  Artifact created: SUCCESS
  Local storage:    SUCCESS
  Google Drive:     FAILED
  Cloudflare R2:    SUCCESS
```

If one destination fails: - Keep successful uploads marked as
successful. - Retry only failed destinations. - Do not rerun the
database dump unless the local artifact is unavailable or invalid. -
Keep the artifact until retry policy and retention rules allow
cleanup. - Show partial success clearly in the UI.

### 5.8 Scheduler

Use `robfig/cron` with an explicitly configured timezone.

Support: - Manual only. - Hourly. - Daily. - Weekly. - Monthly. - Custom
cron expression.

Example expressions:

``` cron
0 23 * * *       # Daily at 23:00
0 */6 * * *      # Every six hours
0 2 * * 0        # Every Sunday at 02:00
```

Requirements: - Persist schedule definitions in SQLite. - On startup,
load enabled schedules. - Prevent overlapping executions for the same
job unless explicitly allowed. - Record missed schedules and apply a
configurable missed-run policy. - Define behavior for daylight-saving
transitions. - Use a persistent queue or execution state table so
pending work survives process restarts. - Scheduler callbacks must
enqueue work only.

### 5.9 Worker pool and execution control

Configurable defaults:

``` yaml
worker:
  max_concurrent_jobs: 2
  queue_size: 50
  retry_attempts: 3
  retry_initial_delay_seconds: 30
  retry_max_delay_seconds: 900
```

These values are examples, not universal sizing recommendations.

Worker requirements: - Bounded concurrency. - Context cancellation. -
Graceful shutdown. - Persistent execution state. - Retry with
exponential backoff and jitter. - Per-job locking. - Resource limits
where feasible. - Clear distinction between failed backup generation and
failed destination upload.

### 5.10 Retention

Support: - Keep last N artifacts. - Keep artifacts for N days. - Daily /
weekly / monthly retention. - Never delete. - Dry-run preview.

Retention must be evaluated per destination. Do not delete the only
known-good copy of an artifact because another destination upload
failed. Deletion should be auditable and should not affect an artifact
currently being restored.

### 5.11 Restore engine

Database restore: - Download the artifact if it is remote. - Verify
checksum. - Decrypt if encrypted. - Confirm database utility
compatibility. - Require explicit target host/database confirmation. -
Show destructive-operation warnings. - Capture restore logs and exit
status.

File restore: - Allow restore to original or custom location. - Support
archive preview. - Validate every extracted path. - Prevent Zip Slip and
TAR path traversal. - Define conflict behavior: skip, overwrite, or
restore to a new directory. - Preserve permissions only when supported
and explicitly requested.

Restore examples:

PostgreSQL custom dump:

``` bash
pg_restore -h HOST -U USER -d TARGET_DATABASE backup.dump
```

MySQL:

``` bash
mysql --host=HOST --user=USER TARGET_DATABASE < backup.sql
```

MariaDB:

``` bash
mariadb --host=HOST --user=USER TARGET_DATABASE < backup.sql
```

The application must not automatically restore into production without
an explicit confirmation step.

------------------------------------------------------------------------

## 6. SQLite Data Model

Use UUIDs for primary keys and UTC timestamps for persisted time values.
Store the configured schedule timezone separately.

Recommended tables:

  Table                       Purpose
  --------------------------- ---------------------------------
  `users`                     Local application users
  `sessions`                  Login sessions
  `settings`                  Application settings
  `database_connections`      Database connection profiles
  `backup_sources`            File/folder source definitions
  `storage_destinations`      Storage provider configurations
  `backup_jobs`               Main job definitions
  `backup_job_sources`        Job-to-source relations
  `backup_job_destinations`   Job-to-destination relations
  `backup_schedules`          Schedule definitions
  `backup_executions`         Execution records
  `execution_destinations`    Per-destination upload state
  `backup_artifacts`          Artifact metadata
  `backup_logs`               Structured execution logs
  `notifications`             Notification history
  `schema_migrations`         Migration tracking

### 6.1 Example `backup_jobs` table

``` sql
CREATE TABLE backup_jobs (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    description TEXT,
    backup_type TEXT NOT NULL,
    compression TEXT,
    encryption_enabled INTEGER NOT NULL DEFAULT 0,
    retention_config TEXT,
    enabled INTEGER NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL
);
```

### 6.2 Example `backup_executions` table

``` sql
CREATE TABLE backup_executions (
    id TEXT PRIMARY KEY,
    backup_job_id TEXT NOT NULL,
    status TEXT NOT NULL,
    trigger_type TEXT NOT NULL,
    started_at DATETIME,
    completed_at DATETIME,
    artifact_id TEXT,
    error_message TEXT,
    created_at DATETIME NOT NULL,
    FOREIGN KEY (backup_job_id) REFERENCES backup_jobs(id)
);
```

### 6.3 Example `backup_artifacts` table

``` sql
CREATE TABLE backup_artifacts (
    id TEXT PRIMARY KEY,
    execution_id TEXT NOT NULL,
    file_name TEXT NOT NULL,
    format TEXT NOT NULL,
    size_bytes INTEGER NOT NULL DEFAULT 0,
    checksum_sha256 TEXT,
    encrypted INTEGER NOT NULL DEFAULT 0,
    encryption_key_id TEXT,
    created_at DATETIME NOT NULL,
    FOREIGN KEY (execution_id) REFERENCES backup_executions(id)
);
```

### 6.4 SQLite operational requirements

-   Enable foreign keys on every connection.
-   Configure a suitable busy timeout.
-   Consider WAL mode for concurrent reads and writes.
-   Keep write transactions short.
-   Use migrations with explicit version tracking.
-   Back up the Vaultory SQLite database itself.
-   Do not store large backup blobs in SQLite; store files in the
    filesystem or remote storage and keep metadata in SQLite.
-   Test behavior on Windows, especially file locking and service
    shutdown.

------------------------------------------------------------------------

## 7. Credential and Application Security

Vaultory has access to sensitive database and storage credentials.
Security must be designed before production deployment.

### 7.1 Credential encryption

-   Encrypt credentials with AES-256-GCM.
-   Keep the master key outside SQLite.
-   Support a key supplied through an environment variable or a
    protected key file.
-   Restrict key-file permissions to the service account.
-   Never log plaintext credentials.
-   Encrypt OAuth refresh tokens and private material where stored.
-   Document backup and recovery of the master key.

If the master key is lost, encrypted credentials may be unrecoverable.
The setup wizard must explain this.

### 7.2 Authentication and sessions

-   Require an initial admin setup before the UI becomes usable.
-   Hash passwords with Argon2id.
-   Use secure, HttpOnly, SameSite cookies.
-   Protect state-changing requests against CSRF.
-   Expire sessions and support logout.
-   Rate-limit login attempts.
-   Do not ship a known default password.

### 7.3 Network defaults

-   Bind to `127.0.0.1` by default.
-   Require explicit configuration to listen on a LAN or public
    interface.
-   Recommend HTTPS through a reverse proxy for remote access.
-   Warn when binding to a non-loopback address without TLS.
-   Do not expose unauthenticated metrics or debug endpoints.

### 7.4 Process execution

-   Use `exec.CommandContext`.
-   Never use `sh -c`, `cmd /c`, or string concatenation for
    user-controlled command input.
-   Validate executable paths.
-   Pass arguments separately.
-   Use restricted service-account permissions.
-   Sanitize and redact stdout/stderr before logging.

### 7.5 Restore and archive safety

-   Prevent path traversal and Zip Slip.
-   Reject absolute archive paths and unsafe `..` segments.
-   Enforce extraction limits where practical.
-   Detect symlink entries and apply an explicit policy.
-   Require confirmation before overwrite or database restore.
-   Protect against SSRF in configurable remote endpoints and OAuth
    callbacks.

------------------------------------------------------------------------

## 8. API Design

Use versioned REST endpoints under `/api/v1`.

  Method   Endpoint                              Purpose
  -------- ------------------------------------- ---------------------------
  GET      `/api/v1/dashboard`                   Dashboard summary
  GET      `/api/v1/database-connections`        List database connections
  POST     `/api/v1/database-connections`        Create connection
  POST     `/api/v1/database-connections/test`   Test connection
  GET      `/api/v1/sources`                     List backup sources
  POST     `/api/v1/sources`                     Create source
  GET      `/api/v1/storage-destinations`        List destinations
  POST     `/api/v1/storage-destinations`        Create destination
  POST     `/api/v1/storage-destinations/test`   Test destination
  GET      `/api/v1/backup-jobs`                 List jobs
  POST     `/api/v1/backup-jobs`                 Create job
  GET      `/api/v1/backup-jobs/{id}`            Job detail
  PUT      `/api/v1/backup-jobs/{id}`            Update job
  DELETE   `/api/v1/backup-jobs/{id}`            Delete job
  POST     `/api/v1/backup-jobs/{id}/run`        Run manually
  GET      `/api/v1/executions`                  Execution history
  GET      `/api/v1/executions/{id}`             Execution detail
  POST     `/api/v1/executions/{id}/cancel`      Cancel execution
  GET      `/api/v1/artifacts`                   List artifacts
  POST     `/api/v1/artifacts/{id}/restore`      Start restore
  GET      `/api/v1/events`                      SSE event stream

API conventions: - Use consistent JSON response envelopes. - Validate
all request payloads. - Use pagination for lists. - Return a
request/correlation ID. - Do not return secrets in read responses. - Use
appropriate HTTP status codes. - Document request and response schemas
with OpenAPI.

------------------------------------------------------------------------

## 9. Frontend and User Experience

### 9.1 Navigation

Recommended main menu:

1.  Dashboard
2.  Database Connections
3.  Backup Sources
4.  Storage Destinations
5.  Backup Jobs
6.  Schedules
7.  Backup History
8.  Restore
9.  Activity Logs
10. Settings

### 9.2 Create backup job wizard

1.  General information.
2.  Select source type and source.
3.  Configure dump/archive options.
4.  Select one or more destinations.
5.  Configure schedule or manual-only mode.
6.  Configure retention.
7.  Review and save.

### 9.3 Execution detail

Show: - Current stage. - Start time and elapsed time. - Source and
artifact name. - Files processed and bytes processed, when measurable. -
Upload progress per destination. - Upload speed where measurable. -
Retry attempts. - Error details. - Cancel action when safe.

Use SSE for live updates. Progress must not be fabricated: when the
total size is unknown, show the current stage and an indeterminate
progress indicator.

### 9.4 UI states

Use explicit states: - Pending - Queued - Running - Compressing -
Encrypting - Uploading - Partially successful - Successful - Failed -
Cancelled

The execution state machine should be defined centrally in the backend
and reflected consistently in the UI.

------------------------------------------------------------------------

## 10. Project Structure

``` text
vaultory/
├── cmd/
│   └── vaultory/
│       └── main.go
├── internal/
│   ├── app/
│   │   └── bootstrap.go
│   ├── config/
│   ├── database/
│   │   ├── sqlite.go
│   │   └── migrations/
│   ├── domain/
│   │   ├── backup/
│   │   ├── source/
│   │   ├── storage/
│   │   ├── execution/
│   │   └── scheduler/
│   ├── modules/
│   │   ├── auth/
│   │   ├── dashboard/
│   │   ├── connections/
│   │   ├── sources/
│   │   ├── destinations/
│   │   ├── jobs/
│   │   ├── executions/
│   │   ├── scheduler/
│   │   ├── restore/
│   │   ├── retention/
│   │   └── logs/
│   ├── providers/
│   │   ├── database/
│   │   │   ├── postgres/
│   │   │   ├── mysql/
│   │   │   └── mariadb/
│   │   └── storage/
│   │       ├── local/
│   │       ├── ftp/
│   │       ├── sftp/
│   │       ├── gdrive/
│   │       ├── s3/
│   │       └── r2/
│   ├── engine/
│   │   ├── worker/
│   │   ├── compressor/
│   │   ├── encryptor/
│   │   ├── checksum/
│   │   └── process/
│   ├── http/
│   │   ├── handlers/
│   │   ├── middleware/
│   │   └── routes/
│   └── platform/
│       ├── linux/
│       └── windows/
├── web/
│   ├── src/
│   ├── public/
│   ├── package.json
│   └── vite.config.ts
├── scripts/
├── docs/
├── go.mod
├── go.sum
├── Makefile
└── README.md
```

The production frontend build should be embedded into the Go binary with
`go:embed`. Keep development mode capable of using the Vite development
server.

------------------------------------------------------------------------

## 11. Configuration and Data Directories

Use OS-appropriate directories rather than hardcoded paths.

### Linux example

``` text
/etc/vaultory/
    config.yaml
    master.key

/var/lib/vaultory/
    vaultory.db
    temp/
    artifacts/

/var/log/vaultory/
    vaultory.log

/opt/vaultory/
    vaultory
```

### Windows example

``` text
C:\Program Files\Vaultory\
    vaultory.exe

C:\ProgramData\Vaultory\
    config.yaml
    master.key
    vaultory.db
    temp\
    artifacts\
    logs\
```

The actual directories should be configurable. The service account must
have only the permissions required to read configured sources, execute
database utilities, and write to Vaultory's data directories.

------------------------------------------------------------------------

## 12. Deployment

### 12.1 Linux systemd

Example service unit:

``` ini
[Unit]
Description=Vaultory Backup Manager
After=network.target

[Service]
Type=simple
User=vaultory
Group=vaultory
ExecStart=/opt/vaultory/vaultory --config /etc/vaultory/config.yaml
Restart=on-failure
RestartSec=5
NoNewPrivileges=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
```

Harden the service further after validating the required filesystem and
process access. Do not enable restrictive sandbox options without
testing backup access to configured source paths.

### 12.2 Windows service

Run `vaultory.exe` as a Windows Service using the Go Windows service
APIs, such as `golang.org/x/sys/windows/svc`.

Requirements: - Start and stop handling. - Graceful worker shutdown. -
Service recovery policy. - Logs under ProgramData. - Restricted service
account. - Configurable data directory.

### 12.3 Build targets

Example build commands:

``` bash
# Linux amd64
GOOS=linux GOARCH=amd64 go build -o dist/vaultory ./cmd/vaultory

# Linux arm64
GOOS=linux GOARCH=arm64 go build -o dist/vaultory ./cmd/vaultory

# Windows amd64
GOOS=windows GOARCH=amd64 go build -o dist/vaultory.exe ./cmd/vaultory
```

Verify all dependencies support the intended cross-compilation targets.
A pure-Go SQLite driver simplifies cross-platform builds.

------------------------------------------------------------------------

## 13. Observability and Reliability

### 13.1 Logging

Use structured logs with: - Timestamp. - Level. - Execution ID. - Job
ID. - Provider name. - Stage. - Error code. - Redacted message.

Never log passwords, access keys, OAuth tokens, private keys, or
encryption keys.

### 13.2 Integrity

For every artifact: - Calculate SHA-256. - Record size. - Record
format. - Record creation time. - Verify archive readability where
possible. - Verify uploaded content when the provider supports reliable
read-back or checksum validation.

### 13.3 Recovery after application restart

On startup: 1. Open and migrate SQLite. 2. Validate application
configuration. 3. Load enabled schedules. 4. Find executions left in
running states. 5. Mark them interrupted or resume only operations that
are explicitly safe to resume. 6. Reconcile incomplete destination
uploads where provider support allows. 7. Requeue eligible retries. 8.
Start scheduler and worker pool.

Do not blindly rerun a database dump after every restart. Use execution
stage and artifact metadata to determine the safe recovery action.

### 13.4 Backup Vaultory itself

Vaultory's own SQLite database and encryption key are critical recovery
material. Provide a documented application-configuration backup
procedure. The database and master key must be protected and backed up
separately from ordinary application artifacts. Restoring the database
without the corresponding key may make stored credentials inaccessible.

------------------------------------------------------------------------

## 14. Testing Strategy

### Unit tests

-   Compression and extraction.
-   Include/exclude matching.
-   Checksum.
-   Encryption/decryption.
-   State transitions.
-   Retention calculations.
-   Path traversal prevention.
-   Credential encryption.

### Integration tests

-   PostgreSQL dump and restore.
-   MySQL dump and restore.
-   MariaDB dump and restore.
-   Local storage upload/download/delete.
-   SFTP upload/download.
-   S3-compatible upload/download.
-   Google Drive OAuth and upload flow.
-   Scheduler restart behavior.
-   SQLite migration and concurrent access.

### Cross-platform tests

-   Linux service lifecycle.
-   Windows service lifecycle.
-   Windows path handling.
-   Permission and file-lock behavior.
-   Process cancellation.
-   Large-file streaming.

### Recovery tests

-   Interrupted backup.
-   Interrupted upload.
-   Destination outage.
-   Full local disk.
-   Invalid credential.
-   Lost network.
-   Corrupted archive.
-   Wrong encryption key.
-   Restore to an existing directory.
-   Restore into a database with existing data.

A release should not be considered production-ready until database and
file restore tests pass.

------------------------------------------------------------------------

## 15. Development Roadmap

### Phase 1 --- MVP

-   Go application bootstrap.
-   SQLite migrations and repositories.
-   Initial admin authentication.
-   React dashboard and navigation.
-   PostgreSQL backup.
-   MySQL backup.
-   MariaDB backup.
-   File/folder backup.
-   ZIP and TAR.GZ.
-   Local storage.
-   Manual execution.
-   Execution history.
-   Basic restore.
-   Linux and Windows builds.

### Phase 2 --- Automation

-   Scheduler.
-   Persistent execution queue.
-   Worker pool.
-   Retry mechanism.
-   Retention policy.
-   SSE monitoring.
-   Cancellation.
-   Startup recovery.

### Phase 3 --- Remote storage

-   FTP / FTPS.
-   SFTP.
-   Google Drive OAuth.
-   AWS S3.
-   Cloudflare R2.
-   Multiple destinations.
-   Per-destination retry and status.

### Phase 4 --- Production hardening

-   Credential encryption.
-   Optional artifact encryption.
-   Checksum verification.
-   Restore preview.
-   Security hardening.
-   Service installers.
-   OpenAPI documentation.
-   Integration and recovery tests.

### Phase 5 --- Advanced features

-   Incremental backup.
-   Differential backup.
-   Notifications.
-   Bandwidth throttling.
-   Object lock / immutable backup where supported.
-   Scheduled restore verification.
-   Advanced retention policies.

------------------------------------------------------------------------

## 16. MVP Acceptance Criteria

    \# Requirement          Acceptance condition
  ---- -------------------- -------------------------------------------------
     1 Linux deployment     Runs as a systemd service
     2 Windows deployment   Runs as a Windows Service
     3 Browser UI           Accessible with authentication
     4 SQLite               Configuration and history persist after restart
     5 PostgreSQL           Backup artifact can be restored
     6 MySQL                Backup artifact can be restored
     7 MariaDB              Backup artifact can be restored
     8 File backup          Selected folders can be archived
     9 Local storage        Artifact can be saved and retrieved
    10 Manual trigger       User can start and monitor a job
    11 Scheduler            Enabled job runs at its configured time
    12 History              Every execution is recorded
    13 Restore              User can restore database and files safely
    14 Restart recovery     Interrupted executions are reconciled safely
    15 Credentials          Secrets are not stored in plaintext
    16 Integrity            Artifact checksum is recorded and verifiable

------------------------------------------------------------------------

## 17. Recommended Implementation Decisions

  Area                  Decision
  --------------------- -------------------------------------------------
  Product name          Vaultory
  Repository / binary   `vaultory`
  Application model     Self-hosted, single-node
  Backend               Go + Chi
  Frontend              React + TypeScript + Vite
  UI                    shadcn/ui + Tailwind CSS
  App database          SQLite
  Database backup       Native vendor utilities
  File archive          ZIP / TAR.GZ
  Scheduler             `robfig/cron` plus persistent execution records
  Execution             Bounded worker pool
  Storage               Provider interface / adapters
  Realtime              SSE
  Secrets               AES-256-GCM with external master key
  Integrity             SHA-256
  Deployment            Single binary + data directory
  Initial user model    Single administrator

### Final architecture recommendation

Build Vaultory as a **single-node, self-hosted backup manager** first.
Keep the backup engine, archive engine, encryption engine, scheduler,
and storage providers as independent modules. This provides a manageable
MVP while leaving room for incremental backups, notifications, immutable
storage, and centralized management in later releases.

The most important production requirement is not merely that backup jobs
finish successfully: **the resulting artifacts must be restorable and
their integrity must be verifiable.**

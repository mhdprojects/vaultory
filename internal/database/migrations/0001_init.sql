CREATE TABLE users (
    id            TEXT PRIMARY KEY,
    username      TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    created_at    TEXT NOT NULL
);

CREATE TABLE sessions (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE,
    expires_at TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX idx_sessions_expires ON sessions(expires_at);

CREATE TABLE settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

CREATE TABLE database_connections (
    id                      TEXT PRIMARY KEY,
    name                    TEXT NOT NULL UNIQUE,
    db_type                 TEXT NOT NULL CHECK (db_type IN ('postgres','mysql','mariadb')),
    host                    TEXT NOT NULL,
    port                    INTEGER NOT NULL,
    username                TEXT NOT NULL,
    password_enc            TEXT NOT NULL,
    database_name           TEXT NOT NULL,
    tls_mode                TEXT NOT NULL DEFAULT 'disable' CHECK (tls_mode IN ('disable','require','verify-full')),
    tool_dir                TEXT NOT NULL DEFAULT '',
    health_enabled          INTEGER NOT NULL DEFAULT 1,
    health_interval_seconds INTEGER NOT NULL DEFAULT 300,
    created_at              TEXT NOT NULL,
    updated_at              TEXT NOT NULL
);

CREATE TABLE health_checks (
    id             TEXT PRIMARY KEY,
    connection_id  TEXT NOT NULL REFERENCES database_connections(id) ON DELETE CASCADE,
    status         TEXT NOT NULL CHECK (status IN ('healthy','degraded','unhealthy')),
    latency_ms     INTEGER NOT NULL DEFAULT 0,
    server_version TEXT NOT NULL DEFAULT '',
    tool_version   TEXT NOT NULL DEFAULT '',
    message        TEXT NOT NULL DEFAULT '',
    checked_at     TEXT NOT NULL
);
CREATE INDEX idx_health_conn_time ON health_checks(connection_id, checked_at DESC);

CREATE TABLE storage_accounts (
    id                TEXT PRIMARY KEY,
    name              TEXT NOT NULL UNIQUE,
    provider          TEXT NOT NULL CHECK (provider IN ('local','ftp','sftp','gdrive','s3','r2')),
    config_json       TEXT NOT NULL DEFAULT '{}',
    secrets_enc       TEXT NOT NULL DEFAULT '',
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL,
    last_test_at      TEXT,
    last_test_ok      INTEGER,
    last_test_message TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_storage_provider ON storage_accounts(provider);

CREATE TABLE backup_jobs (
    id                   TEXT PRIMARY KEY,
    name                 TEXT NOT NULL UNIQUE,
    description          TEXT NOT NULL DEFAULT '',
    job_type             TEXT NOT NULL CHECK (job_type IN ('database','files')),
    connection_id        TEXT REFERENCES database_connections(id) ON DELETE RESTRICT,
    files_config_json    TEXT NOT NULL DEFAULT '',
    zip_level            INTEGER NOT NULL DEFAULT 6 CHECK (zip_level BETWEEN 0 AND 9),
    schedule_cron        TEXT,
    timezone             TEXT NOT NULL DEFAULT 'UTC',
    allow_overlap        INTEGER NOT NULL DEFAULT 0,
    retention_keep_last  INTEGER,
    retention_keep_days  INTEGER,
    enabled              INTEGER NOT NULL DEFAULT 1,
    created_at           TEXT NOT NULL,
    updated_at           TEXT NOT NULL,
    CHECK ((job_type = 'database' AND connection_id IS NOT NULL) OR
           (job_type = 'files'    AND files_config_json <> ''))
);

CREATE TABLE backup_job_destinations (
    job_id     TEXT NOT NULL REFERENCES backup_jobs(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES storage_accounts(id) ON DELETE RESTRICT,
    remote_dir TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (job_id, account_id)
);

CREATE TABLE backup_executions (
    id              TEXT PRIMARY KEY,
    job_id          TEXT NOT NULL REFERENCES backup_jobs(id) ON DELETE CASCADE,
    trigger_type    TEXT NOT NULL CHECK (trigger_type IN ('manual','schedule','retry')),
    status          TEXT NOT NULL CHECK (status IN ('queued','running','succeeded','partial','failed','cancelled','interrupted')),
    stage           TEXT NOT NULL DEFAULT '' CHECK (stage IN ('','dumping','archiving','validating','uploading')),
    attempt         INTEGER NOT NULL DEFAULT 1,
    queued_at       TEXT NOT NULL,
    started_at      TEXT,
    finished_at     TEXT,
    error_message   TEXT NOT NULL DEFAULT '',
    files_count     INTEGER NOT NULL DEFAULT 0,
    bytes_processed INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX idx_exec_job ON backup_executions(job_id, queued_at DESC);
CREATE INDEX idx_exec_status ON backup_executions(status, queued_at);

CREATE TABLE backup_artifacts (
    id           TEXT PRIMARY KEY,
    execution_id TEXT NOT NULL UNIQUE REFERENCES backup_executions(id) ON DELETE CASCADE,
    file_name    TEXT NOT NULL,
    size_bytes   INTEGER NOT NULL,
    sha256       TEXT NOT NULL,
    staging_path TEXT,
    created_at   TEXT NOT NULL
);

CREATE TABLE execution_destinations (
    id             TEXT PRIMARY KEY,
    execution_id   TEXT NOT NULL REFERENCES backup_executions(id) ON DELETE CASCADE,
    account_id     TEXT NOT NULL REFERENCES storage_accounts(id) ON DELETE RESTRICT,
    object_key     TEXT NOT NULL,
    status         TEXT NOT NULL CHECK (status IN ('pending','uploading','succeeded','failed','skipped')),
    attempts       INTEGER NOT NULL DEFAULT 0,
    next_retry_at  TEXT,
    bytes_uploaded INTEGER NOT NULL DEFAULT 0,
    error_message  TEXT NOT NULL DEFAULT '',
    started_at     TEXT,
    finished_at    TEXT,
    deleted_at     TEXT,
    UNIQUE (execution_id, account_id)
);
CREATE INDEX idx_execdest_status ON execution_destinations(status, next_retry_at);

CREATE TABLE backup_logs (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    execution_id TEXT NOT NULL REFERENCES backup_executions(id) ON DELETE CASCADE,
    ts           TEXT NOT NULL,
    level        TEXT NOT NULL,
    stage        TEXT NOT NULL DEFAULT '',
    message      TEXT NOT NULL
);
CREATE INDEX idx_logs_exec ON backup_logs(execution_id, id);

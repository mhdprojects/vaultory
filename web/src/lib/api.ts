export class ApiError extends Error {
  constructor(
    public status: number,
    public code: string,
    message: string,
    public details?: unknown,
  ) {
    super(message);
    this.name = "ApiError";
  }
}

interface Envelope<T> {
  data?: T | null;
  error?: { code?: string; message?: string; details?: unknown } | null;
  request_id?: string;
}

const CREDENTIAL_PATHS = new Set(["/auth/login", "/auth/setup"]);

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  // Backend (internal/api/middleware.go) requires X-Vaultory-CSRF: 1 on non-safe methods.
  const headers: Record<string, string> = { "X-Vaultory-CSRF": "1" };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const res = await fetch(`/api/v1${path}`, {
    method,
    headers,
    credentials: "same-origin",
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  let payload: Envelope<T> | null = null;
  try {
    payload = (await res.json()) as Envelope<T>;
  } catch {
    // Empty or non-JSON body (e.g. proxy error page): fall through to the status-based error below.
  }
  if (!res.ok) {
    // A 401 from the credential endpoints means "wrong password", not "session expired": the login page
    // handles it itself, so do not broadcast it (that would bounce the user around the login screen).
    if (res.status === 401 && !CREDENTIAL_PATHS.has(path)) window.dispatchEvent(new Event("vaultory:unauthorized"));
    const e = payload?.error;
    throw new ApiError(res.status, e?.code ?? "error", e?.message ?? `HTTP ${res.status}`, e?.details);
  }
  return payload?.data as T;
}

export const api = {
  get: <T>(p: string) => request<T>("GET", p),
  post: <T>(p: string, b?: unknown) => request<T>("POST", p, b ?? {}),
  put: <T>(p: string, b: unknown) => request<T>("PUT", p, b),
  del: <T>(p: string) => request<T>("DELETE", p),
};

/** Builds "?a=1&b=x" from params, skipping undefined, null and empty-string values. "" when nothing is set. */
export function qs(params: Record<string, string | number | boolean | null | undefined>): string {
  const sp = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === null || v === "") continue;
    sp.append(k, String(v));
  }
  const out = sp.toString();
  return out ? `?${out}` : "";
}

// ---- types (mirror backend JSON; verified against internal/* json tags) ----
export type DBType = "postgres" | "mysql" | "mariadb";
export type ExecStatus = "queued" | "running" | "succeeded" | "partial" | "failed" | "cancelled" | "interrupted";
export type DestStatus = "pending" | "uploading" | "succeeded" | "failed" | "skipped";
export type HealthStatus = "healthy" | "degraded" | "unhealthy";
export type ExecStage = "" | "dumping" | "archiving" | "validating" | "uploading";

// ---- auth (internal/api/handlers_auth.go, internal/auth/store.go) ----
/** GET /auth/status */
export interface AuthStatus {
  setup_required: boolean;
}
/** Returned by POST /auth/setup, POST /auth/login and GET /auth/me. */
export interface User {
  id: string;
  username: string;
  /** True while the password was never changed from the default; the server blocks other endpoints. */
  must_change_password?: boolean;
}
/** Validation in internal/auth/service.go (minUsername/maxUsername/minPassword). */
export const AUTH_LIMITS = { minUsername: 3, maxUsername: 64, minPassword: 10 } as const;

// ---- SSE payloads (GET /events; see internal/worker, internal/app, internal/api publishers) ----
export interface ExecutionUpdatedEvent {
  id: string;
  job_id: string;
  status: ExecStatus;
  stage: ExecStage;
}
export interface DestinationUpdatedEvent {
  execution_id: string;
  id: string;
  account_id: string;
  status: DestStatus;
  bytes_uploaded: number;
}
export interface HealthChangedEvent {
  connection_id: string;
  status: HealthStatus;
  message: string;
}

export interface HealthRecord {
  id: string;
  connection_id: string;
  status: HealthStatus;
  latency_ms: number;
  server_version: string;
  tool_version: string;
  message: string;
  checked_at: string;
}
/** Result of a test/check call that is not persisted (domain.HealthResult). */
export interface HealthResult {
  status: HealthStatus;
  latency_ms: number;
  server_version: string;
  tool_version: string;
  message: string;
}
export interface Connection {
  id: string;
  name: string;
  db_type: DBType;
  host: string;
  port: number;
  username: string;
  password_set: boolean;
  password_unreadable: boolean;
  database_name: string;
  tls_mode: string;
  tool_dir: string;
  health_enabled: boolean;
  health_interval_seconds: number;
  created_at: string;
  updated_at: string;
  health: HealthRecord | null;
}
/** Job names from a 409 in_use error (internal/api: details.jobs); null for any other error, [] when none listed. */
export function inUseJobs(err: unknown): string[] | null {
  if (!(err instanceof ApiError) || err.code !== "in_use") return null;
  const jobs = (err.details as { jobs?: unknown } | undefined)?.jobs;
  return Array.isArray(jobs) ? jobs.filter((j): j is string => typeof j === "string") : [];
}

// ---- storage accounts (internal/accounts/model.go PublicAccount, service.go TestResult) ----
export type Provider = "local" | "sftp" | "ftp" | "s3" | "r2" | "gdrive";
/** Result of POST /storage-accounts/{id}/test and POST /storage-accounts/test (HTTP 200 even when ok is false). */
export interface StorageTestResult {
  ok: boolean;
  message: string;
  /** Set when an SFTP server presented a host key that is not (or no longer) trusted. */
  host_key_fingerprint?: string;
  host_key_mismatch?: boolean;
}
/** Secrets are never returned: secrets_set only says which secret fields are stored. */
export interface StorageAccount {
  id: string;
  name: string;
  provider: Provider;
  config: Record<string, unknown>;
  secrets_set: Record<string, boolean>;
  secrets_unreadable: boolean;
  /** Backups in this account older than this many days are deleted automatically; 0 = never. */
  retention_days: number;
  created_at: string;
  updated_at: string;
  last_test_ok: boolean | null;
  last_test_at: string | null;
  last_test_message: string;
}
export interface JobDestination {
  account_id: string;
  remote_dir: string;
}
export interface Job {
  id: string;
  name: string;
  description: string;
  job_type: "database" | "files";
  connection_id?: string;
  files_config?: unknown;
  zip_level: number;
  schedule_cron: string;
  timezone: string;
  allow_overlap: boolean;
  retention_keep_last: number | null;
  retention_keep_days: number | null;
  enabled: boolean;
  destinations: JobDestination[];
  created_at: string;
  updated_at: string;
}
export interface Execution {
  id: string;
  job_id: string;
  job_name?: string;
  trigger_type: "manual" | "schedule" | "retry";
  status: ExecStatus;
  stage: ExecStage;
  attempt: number;
  queued_at: string;
  started_at: string | null;
  finished_at: string | null;
  error_message: string;
  files_count: number;
  bytes_processed: number;
  /** Only set by GET /executions: id of a successful Local destination that can be downloaded. */
  download_dest_id?: string;
}
export interface Destination {
  id: string;
  execution_id: string;
  account_id: string;
  account_name: string;
  provider: string;
  object_key: string;
  status: DestStatus;
  attempts: number;
  next_retry_at: string | null;
  bytes_uploaded: number;
  error_message: string;
  started_at: string | null;
  finished_at: string | null;
  deleted_at: string | null;
}
export interface Artifact {
  id: string;
  execution_id: string;
  file_name: string;
  size_bytes: number;
  sha256: string;
  staged: boolean;
  created_at: string;
}
export interface ExecutionDetail extends Execution {
  artifact: Artifact | null;
  destinations: Destination[];
}
export interface LogEntry {
  id: number;
  ts: string;
  level: string;
  stage: string;
  message: string;
}
export interface Dashboard {
  running: number;
  queued: number;
  succeeded: number;
  partial: number;
  failed: number;
  last_backup_at: string | null;
  next_run: { at: string; job_name: string } | null;
  tracked_bytes: number;
  health: { healthy: number; degraded: number; unhealthy: number; unknown: number };
}

// ---- jobs (internal/jobs/model.go Input, internal/backup/files/config.go Config) ----
/** files_config of a files job. Unknown keys are rejected by the backend (DisallowUnknownFields). */
export interface FilesConfig {
  /** Absolute paths on the server running Vaultory. */
  paths: string[];
  include: string[];
  exclude: string[];
  include_hidden: boolean;
  symlinks: "skip" | "follow";
  fail_on_read_error: boolean;
}
/** Body of POST /jobs and PUT /jobs/{id}. PUT has replace semantics: always send every field. */
export interface JobInput {
  name: string;
  description: string;
  job_type: "database" | "files";
  /** Only for database jobs. */
  connection_id?: string;
  /** Only for files jobs. */
  files_config?: FilesConfig;
  zip_level: number;
  schedule_cron: string;
  timezone: string;
  allow_overlap: boolean;
  retention_keep_last: number | null;
  retention_keep_days: number | null;
  enabled: boolean;
  destinations: JobDestination[];
}
/** Validation limits from internal/jobs/validate.go. */
export const JOB_LIMITS = { maxName: 64, maxDescription: 500, maxDestinations: 20, maxKeepLast: 10000, maxKeepDays: 36500 } as const;

/** Rebuilds the full update input from a stored job (used by the enabled toggle). */
export function jobToInput(j: Job, patch: Partial<JobInput> = {}): JobInput {
  const out: JobInput = {
    name: j.name,
    description: j.description,
    job_type: j.job_type,
    zip_level: j.zip_level,
    schedule_cron: j.schedule_cron,
    timezone: j.timezone,
    allow_overlap: j.allow_overlap,
    retention_keep_last: j.retention_keep_last ?? null,
    retention_keep_days: j.retention_keep_days ?? null,
    enabled: j.enabled,
    destinations: j.destinations.map((d) => ({ account_id: d.account_id, remote_dir: d.remote_dir })),
  };
  if (j.job_type === "database") out.connection_id = j.connection_id ?? "";
  else out.files_config = j.files_config as FilesConfig;
  return { ...out, ...patch };
}

/** Bounds for StorageAccount.retention_days (internal/accounts/model.go). */
export const ACCOUNT_RETENTION = { default: 7, max: 36500 } as const;

// ---- settings (internal/api/handlers_settings.go; GET/PUT /settings) ----
export interface AppSettings {
  /** How long (days) staged local artifacts are kept before being deleted. */
  staging_retention_days: number;
  /** Value from config.yaml (worker.staging_retention_days), used until changed here. */
  staging_retention_days_default: number;
  staging_retention_days_min: number;
  staging_retention_days_max: number;
}

// ---- retention (internal/retention/service.go; GET /jobs/{id}/retention-preview returns Candidate[]) ----
export interface RetentionCandidate {
  destination_id: string;
  execution_id: string;
  account_id: string;
  account_name: string;
  object_key: string;
  created_at: string;
}
/** POST /jobs/{id}/retention-apply. */
export interface RetentionResult {
  deleted: number;
  errors: string[];
}
/** retention.maxDeletesPerRun: one apply deletes at most this many objects (oldest first). */
export const RETENTION_MAX_DELETES_PER_RUN = 500;

/** POST /executions/{id}/cancel: status is the re-read status (a running execution may still end differently). */
export interface CancelResult {
  cancel_requested: boolean;
  status?: ExecStatus;
}

const FRIENDLY: Record<string, string> = {
  overlap: "Job already has a queued or running execution",
  busy: "Job has queued or running executions; wait for them to finish or cancel them first",
  no_artifact: "No staged artifact is available anymore; run the job again",
  invalid_state: "This action is not allowed in the execution's current state",
  not_found: "Not found: it may have been deleted",
};

/** User-facing message for an error from api.* (friendly text for known codes, backend message otherwise). */
export function errorMessage(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.status === 499) return "Request was cancelled";
    return FRIENDLY[err.code] ?? err.message;
  }
  if (err instanceof TypeError) return "Cannot reach the server; check your connection";
  return err instanceof Error ? err.message : String(err);
}

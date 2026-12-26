import { z } from "zod";
import type { Provider } from "./api";

/**
 * Declarative per-provider form fields. Keys mirror the backend JSON exactly:
 * config  -> internal/storage/{local,sftp,ftp,objstore,gdrive} Config structs (decoded strictly: unknown keys are rejected),
 * secrets -> internal/storage.Secrets (password, private_key, passphrase, client_secret, access_key, secret_key).
 * refresh_token is never entered by hand: it is written by the Google Drive OAuth callback.
 */
export interface Field {
  key: string;
  label: string;
  kind: "config" | "secret";
  type?: "text" | "password" | "number" | "textarea" | "checkbox" | "select";
  required?: boolean;
  placeholder?: string;
  hint?: string;
  options?: { value: string; label: string }[];
  /** Initial value for a new account. */
  default?: string | boolean;
  /** Field is only shown (and sent) when this returns true. */
  showIf?: (values: FormValues) => boolean;
}

export type FormValues = Record<string, string | boolean | undefined>;
export type FieldErrors = Record<string, string>;

const host: Field = { key: "host", label: "Host", kind: "config", required: true };
const username: Field = { key: "username", label: "Username", kind: "config", required: true };
const remoteDir: Field = {
  key: "remote_dir",
  label: "Remote directory",
  kind: "config",
  required: true,
  placeholder: "/backups",
  hint: "Absolute path on the server.",
};
const prefix: Field = { key: "prefix", label: "Prefix (optional)", kind: "config", placeholder: "vaultory/" };
const accessKey: Field = { key: "access_key", label: "Access key ID", kind: "secret", type: "password", required: true };
const secretKey: Field = { key: "secret_key", label: "Secret access key", kind: "secret", type: "password", required: true };

export const PROVIDERS: Record<Provider, { label: string; fields: Field[] }> = {
  local: {
    label: "Local folder",
    fields: [
      { key: "base_path", label: "Base path", kind: "config", required: true, placeholder: "/var/backups/vaultory", hint: "Absolute path on the Vaultory server." },
    ],
  },
  sftp: {
    label: "SFTP",
    fields: [
      host,
      { key: "port", label: "Port", kind: "config", type: "number", required: true, default: "22" },
      username,
      remoteDir,
      {
        key: "auth",
        label: "Authentication",
        kind: "config",
        type: "select",
        default: "password",
        options: [
          { value: "password", label: "Password" },
          { value: "key", label: "Private key" },
        ],
      },
      { key: "password", label: "Password", kind: "secret", type: "password", required: true, showIf: (v) => v.auth !== "key" },
      { key: "private_key", label: "Private key", kind: "secret", type: "textarea", required: true, placeholder: "-----BEGIN OPENSSH PRIVATE KEY-----", showIf: (v) => v.auth === "key" },
      { key: "passphrase", label: "Key passphrase (optional)", kind: "secret", type: "password", showIf: (v) => v.auth === "key" },
      { key: "host_key_fingerprint", label: "Host key fingerprint", kind: "config", required: true, placeholder: "SHA256:…" },
    ],
  },
  ftp: {
    label: "FTP / FTPS",
    fields: [
      host,
      { key: "port", label: "Port", kind: "config", type: "number", required: true, default: "21" },
      username,
      { key: "password", label: "Password", kind: "secret", type: "password", required: true },
      remoteDir,
      {
        key: "tls_mode",
        label: "TLS",
        kind: "config",
        type: "select",
        default: "explicit",
        options: [
          { value: "explicit", label: "Explicit FTPS (AUTH TLS)" },
          { value: "implicit", label: "Implicit FTPS" },
          { value: "none", label: "None (plain FTP, insecure)" },
        ],
      },
      {
        key: "tls_insecure_skip_verify",
        label: "Skip certificate verification (insecure)",
        kind: "config",
        type: "checkbox",
        default: false,
        showIf: (v) => v.tls_mode !== "none",
      },
    ],
  },
  s3: {
    label: "Amazon S3 / compatible",
    fields: [
      { key: "bucket", label: "Bucket", kind: "config", required: true },
      { key: "region", label: "Region", kind: "config", placeholder: "us-east-1", hint: "Required unless a custom endpoint is set." },
      { key: "endpoint", label: "Endpoint (optional)", kind: "config", placeholder: "https://minio.example.com", hint: "Leave blank for AWS; set for MinIO, Wasabi, etc." },
      prefix,
      { key: "path_style", label: "Path-style addressing", kind: "config", type: "checkbox", default: false },
      accessKey,
      secretKey,
    ],
  },
  r2: {
    label: "Cloudflare R2",
    fields: [
      { key: "account_id", label: "Account ID", kind: "config", required: true },
      { key: "bucket", label: "Bucket", kind: "config", required: true },
      prefix,
      accessKey,
      secretKey,
    ],
  },
  gdrive: {
    label: "Google Drive",
    fields: [
      { key: "client_id", label: "OAuth client ID", kind: "config", required: true },
      { key: "client_secret", label: "OAuth client secret", kind: "secret", type: "password", required: true },
      { key: "folder_name", label: "Folder name", kind: "config", placeholder: "Vaultory", hint: "Top-level Drive folder; defaults to Vaultory." },
    ],
  },
};

export const PROVIDER_KEYS = Object.keys(PROVIDERS) as Provider[];

const NUMERIC = new Set(["port"]);

export function visibleFields(provider: Provider, values: FormValues): Field[] {
  return PROVIDERS[provider].fields.filter((f) => !f.showIf || f.showIf(values));
}

export function defaultValues(provider: Provider): FormValues {
  const out: FormValues = {};
  for (const f of PROVIDERS[provider].fields) {
    if (f.default !== undefined) out[f.key] = f.default;
    else out[f.key] = f.type === "checkbox" ? false : "";
  }
  return out;
}

/** Form values from a saved account's config. Secrets are never returned by the API and start blank. */
export function valuesFromConfig(provider: Provider, config: Record<string, unknown>): FormValues {
  const out = defaultValues(provider);
  for (const f of PROVIDERS[provider].fields) {
    if (f.kind === "secret") continue;
    const v = config[f.key];
    if (v === undefined || v === null) continue;
    out[f.key] = f.type === "checkbox" ? v === true : String(v);
  }
  return out;
}

export interface AccountPayload {
  name: string;
  provider: Provider;
  config: Record<string, unknown>;
  secrets: Record<string, string>;
  /** Account-level retention in days (0 = never delete). Set by the form, not by buildPayload. */
  retention_days?: number;
}

/** Parses the retention field: a whole number 0..36500, or null when invalid. */
export function parseRetention(raw: string): number | null {
  const t = raw.trim();
  if (t === "" || !/^\d+$/.test(t)) return null;
  const n = Number(t);
  return n <= 36500 ? n : null;
}

/**
 * buildPayload splits form values into {name, provider, config, secrets} (accounts.Input).
 * Only fields declared (and visible) for the provider are sent. Empty secrets are omitted: on update the
 * backend merges them, so a blank field keeps the stored value (storage.Secrets.Merge).
 */
export function buildPayload(provider: Provider, values: FormValues): AccountPayload {
  const config: Record<string, unknown> = {};
  const secrets: Record<string, string> = {};
  for (const f of visibleFields(provider, values)) {
    const v = values[f.key];
    if (f.type === "checkbox") {
      config[f.key] = v === true;
      continue;
    }
    if (v === undefined || typeof v === "boolean" || v.trim() === "") continue;
    // Whitespace-only secrets count as blank (kept on update); real values are sent verbatim.
    if (f.kind === "secret") secrets[f.key] = v;
    else config[f.key] = NUMERIC.has(f.key) ? Number(v.trim()) : v.trim();
  }
  return { name: String(values.name ?? "").trim(), provider, config, secrets };
}

const str = (v: FormValues[string]) => (typeof v === "string" ? v.trim() : "");
const ABS_ANY = /^(\/|[A-Za-z]:[\\/]|\\\\)/; // POSIX or Windows absolute path (server OS is unknown)

const nameSchema = z.string().trim().min(1, "Name is required").max(64, "Name must be at most 64 characters");
const portSchema = z.string().trim().regex(/^\d+$/, "Port must be between 1 and 65535").refine((v) => Number(v) >= 1 && Number(v) <= 65535, "Port must be between 1 and 65535");
const httpUrlSchema = z.string().refine((v) => {
  try {
    const u = new URL(v);
    return (u.protocol === "http:" || u.protocol === "https:") && u.hostname !== "" && !u.username && !u.search && !u.hash;
  } catch {
    return false;
  }
}, "Endpoint must be an http(s) URL without credentials, query or fragment");

/**
 * Client-side checks mirroring the provider constructors (internal/storage/*). The backend re-validates.
 * A required secret may stay blank only when it is already stored (secretsSet) and readable.
 */
export function validateAccount(provider: Provider, values: FormValues, opts: { secretsSet: Record<string, boolean> }): FieldErrors {
  const errors: FieldErrors = {};
  const add = (key: string, msg: string) => {
    errors[key] ??= msg;
  };
  const name = nameSchema.safeParse(values.name ?? "");
  if (!name.success) add("name", name.error.issues[0].message);

  for (const f of visibleFields(provider, values)) {
    const v = str(values[f.key]);
    if (!f.required || v !== "") continue;
    if (f.kind === "secret") {
      if (!opts.secretsSet[f.key]) add(f.key, `${f.label} is required`);
    } else if (f.key === "host_key_fingerprint") {
      add(f.key, "Scan and trust the server's host key, or paste its SHA256 fingerprint");
    } else {
      add(f.key, `${f.label} is required`);
    }
  }

  const has = (k: string) => visibleFields(provider, values).some((f) => f.key === k);
  if (has("port") && str(values.port) !== "") {
    const p = portSchema.safeParse(values.port);
    if (!p.success) add("port", p.error.issues[0].message);
  }
  if (has("host") && /[\s/\\]/.test(str(values.host))) add("host", "Host must not contain spaces or slashes");
  if (has("remote_dir") && str(values.remote_dir) !== "" && !str(values.remote_dir).startsWith("/")) {
    add("remote_dir", "Remote directory must be an absolute path (start with /)");
  }
  if (has("host_key_fingerprint") && str(values.host_key_fingerprint) !== "" && !str(values.host_key_fingerprint).startsWith("SHA256:")) {
    add("host_key_fingerprint", "Fingerprint must look like SHA256:…");
  }
  if (provider === "local" && str(values.base_path) !== "" && !ABS_ANY.test(str(values.base_path))) {
    add("base_path", "Base path must be an absolute path");
  }
  if (provider === "s3") {
    const endpoint = str(values.endpoint);
    if (endpoint !== "") {
      const e = httpUrlSchema.safeParse(endpoint);
      if (!e.success) add("endpoint", e.error.issues[0].message);
    } else if (str(values.region) === "") {
      add("region", "Region is required unless a custom endpoint is set");
    }
  }
  if (provider === "r2" && str(values.account_id) !== "" && !/^[A-Za-z0-9]+$/.test(str(values.account_id))) {
    add("account_id", "Account ID must be alphanumeric");
  }
  if (provider === "gdrive") {
    const folder = str(values.folder_name);
    if (/[/\\]/.test(folder)) add("folder_name", "Folder name must not contain slashes");
    else if (folder === "." || folder === "..") add("folder_name", "Invalid folder name");
  }
  return errors;
}

/** One-line summary of where an account stores backups (no secrets). */
export function describeAccount(provider: Provider, config: Record<string, unknown>): string {
  const s = (k: string) => (typeof config[k] === "string" || typeof config[k] === "number" ? String(config[k]) : "");
  switch (provider) {
    case "local":
      return s("base_path");
    case "sftp":
    case "ftp":
      return `${s("username")}@${s("host")}:${s("port")}${s("remote_dir")}`;
    case "s3":
      return [s("endpoint"), s("bucket"), s("prefix")].filter(Boolean).join(" / ");
    case "r2":
      return [s("bucket"), s("prefix")].filter(Boolean).join(" / ");
    case "gdrive":
      return `Folder: ${s("folder_name") || "Vaultory"}`;
  }
}

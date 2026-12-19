import { useState, type FormEvent, type ReactNode } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { z } from "zod";
import { api, type Connection, type DBType, type HealthResult } from "@/lib/api";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { StatusBadge } from "@/components/StatusBadge";

// Mirrors internal/connections/store.go normalize() and internal/health/dsn.go ValidateTLSMode().
const DB_TYPES: { value: DBType; label: string }[] = [
  { value: "postgres", label: "PostgreSQL" },
  { value: "mysql", label: "MySQL" },
  { value: "mariadb", label: "MariaDB" },
];
const TLS_MODES = ["disable", "require", "verify-full"] as const;
const MIN_HEALTH_INTERVAL = 30;
const DEFAULT_HEALTH_INTERVAL = 300;

interface FormValues {
  name: string;
  db_type: DBType;
  host: string;
  port: string;
  username: string;
  password: string;
  database_name: string;
  tls_mode: string;
  tool_dir: string;
  health_enabled: boolean;
  health_interval_seconds: string;
}
type Field = keyof FormValues;
type Errors = Partial<Record<Field, string>>;

/** Request body of POST /connections, PUT /connections/{id} and POST /connections/test (connections.Input). */
export interface ConnectionInput {
  name: string;
  db_type: DBType;
  host: string;
  port: number;
  username: string;
  /** Omitted on update when blank: the backend then keeps the stored password. */
  password?: string;
  database_name: string;
  tls_mode: string;
  tool_dir: string;
  health_enabled: boolean;
  health_interval_seconds: number;
}

const required = (label: string) => z.string().trim().min(1, `${label} is required`);
const noLeadingDash = (label: string) => (v: string) => !v.trim().startsWith("-") || `${label} must not start with '-'`;
const schema = z.object({
  name: required("Name").max(64, "Name must be at most 64 characters"),
  host: required("Host").refine((v) => !/\s/.test(v.trim()), "Host must not contain spaces"),
  port: z
    .string()
    .trim()
    .refine((v) => v === "" || (/^\d+$/.test(v) && Number(v) >= 1 && Number(v) <= 65535), "Port must be between 1 and 65535"),
  username: required("Username"),
  database_name: required("Database name"),
  tool_dir: z.string(),
  health_interval_seconds: z
    .string()
    .trim()
    .refine((v) => /^\d+$/.test(v) && Number(v) >= MIN_HEALTH_INTERVAL, `Interval must be at least ${MIN_HEALTH_INTERVAL} seconds`),
});

function validate(v: FormValues, passwordRequired: string | null): Errors {
  const errors: Errors = {};
  const res = schema.safeParse(v);
  if (!res.success) {
    for (const issue of res.error.issues) {
      const key = issue.path[0] as Field;
      errors[key] ??= issue.message;
    }
  }
  for (const [field, label] of [["username", "Username"], ["database_name", "Database name"], ["host", "Host"]] as const) {
    const msg = noLeadingDash(label)(v[field]);
    if (msg !== true) errors[field] ??= msg;
  }
  // Backend requires an absolute path; checking the leading character covers POSIX and Windows paths.
  if (v.tool_dir.trim() !== "" && !/^(\/|[A-Za-z]:[\\/]|\\\\)/.test(v.tool_dir.trim())) {
    errors.tool_dir = "Tool directory must be an absolute path";
  }
  if (passwordRequired && v.password === "") errors.password = passwordRequired;
  return errors;
}

function toInput(v: FormValues, includePassword: boolean): ConnectionInput {
  const out: ConnectionInput = {
    name: v.name.trim(),
    db_type: v.db_type,
    host: v.host.trim(),
    port: v.port.trim() === "" ? 0 : Number(v.port), // 0 = backend default (5432 / 3306)
    username: v.username,
    database_name: v.database_name,
    tls_mode: v.tls_mode,
    tool_dir: v.tool_dir.trim(),
    health_enabled: v.health_enabled,
    health_interval_seconds: Number(v.health_interval_seconds),
  };
  if (includePassword) out.password = v.password;
  return out;
}

function initialValues(c: Connection | null): FormValues {
  return {
    name: c?.name ?? "",
    db_type: c?.db_type ?? "postgres",
    host: c?.host ?? "",
    port: c ? String(c.port) : "",
    username: c?.username ?? "",
    password: "", // never pre-filled: the API does not return passwords
    database_name: c?.database_name ?? "",
    tls_mode: c?.tls_mode || "disable",
    tool_dir: c?.tool_dir ?? "",
    health_enabled: c?.health_enabled ?? true,
    health_interval_seconds: String(c?.health_interval_seconds ?? DEFAULT_HEALTH_INTERVAL),
  };
}

const selectClass =
  "h-8 w-full rounded-lg border border-input bg-transparent px-2.5 text-sm outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50 aria-invalid:border-destructive";

export function ConnectionForm({ connection, onClose }: { connection: Connection | null; onClose: () => void }) {
  const qc = useQueryClient();
  const isEdit = connection !== null;
  const mustReenterPassword = isEdit && connection.password_unreadable;
  const [values, setValues] = useState<FormValues>(() => initialValues(connection));
  const [errors, setErrors] = useState<Errors>({});

  const test = useMutation({
    mutationFn: (input: ConnectionInput) => api.post<HealthResult>("/connections/test", input),
  });
  const save = useMutation({
    mutationFn: (input: ConnectionInput) =>
      isEdit ? api.put<Connection>(`/connections/${connection.id}`, input) : api.post<Connection>("/connections", input),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["connections"] });
      void qc.invalidateQueries({ queryKey: ["dashboard"] });
      onClose();
    },
  });
  const busy = test.isPending || save.isPending;

  function set<K extends Field>(field: K, value: FormValues[K]) {
    setValues((v) => ({ ...v, [field]: value }));
    setErrors((e) => (e[field] ? { ...e, [field]: undefined } : e));
    if (test.data || test.error) test.reset(); // a result for other values would be misleading
  }

  function runTest() {
    if (busy) return;
    // POST /connections/test always needs the password (stored one is never sent back to the client).
    const errs = validate(values, isEdit ? "Password is required to test the connection" : "Password is required");
    setErrors(errs);
    if (Object.keys(errs).length > 0) return;
    test.mutate(toInput(values, true));
  }

  function submit(e: FormEvent) {
    e.preventDefault();
    if (busy) return;
    const pwMsg = !isEdit ? "Password is required" : mustReenterPassword ? "Password is required (stored one cannot be decrypted)" : null;
    const errs = validate(values, pwMsg);
    setErrors(errs);
    if (Object.keys(errs).length > 0) return;
    save.mutate(toInput(values, !isEdit || values.password !== ""));
  }

  const err = (field: Field) =>
    errors[field] ? (
      <p id={`conn-${field}-error`} className="text-xs text-red-600">
        {errors[field]}
      </p>
    ) : null;
  const aria = (field: Field) => ({
    "aria-invalid": errors[field] ? true : undefined,
    "aria-describedby": errors[field] ? `conn-${field}-error` : undefined,
  });
  const field = (id: Field, label: string, control: ReactNode, hint?: string) => (
    <div className="space-y-1">
      <Label htmlFor={`conn-${id}`}>{label}</Label>
      {control}
      {hint && <p className="text-xs text-slate-500">{hint}</p>}
      {err(id)}
    </div>
  );

  return (
    <Dialog open onOpenChange={(open) => !open && !save.isPending && onClose()}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{isEdit ? `Edit ${connection.name}` : "Add database"}</DialogTitle>
          <DialogDescription>Connection details used for backups and health checks.</DialogDescription>
        </DialogHeader>
        <form onSubmit={submit} noValidate className="space-y-3">
          {field(
            "name",
            "Name",
            <Input id="conn-name" value={values.name} onChange={(e) => set("name", e.target.value)} {...aria("name")} />,
          )}
          <div className="grid grid-cols-2 gap-3">
            {field(
              "db_type",
              "Database type",
              <select
                id="conn-db_type"
                className={selectClass}
                value={values.db_type}
                onChange={(e) => set("db_type", e.target.value as DBType)}
              >
                {DB_TYPES.map((t) => (
                  <option key={t.value} value={t.value}>
                    {t.label}
                  </option>
                ))}
              </select>,
            )}
            {field(
              "tls_mode",
              "TLS mode",
              <select id="conn-tls_mode" className={selectClass} value={values.tls_mode} onChange={(e) => set("tls_mode", e.target.value)}>
                {TLS_MODES.map((m) => (
                  <option key={m} value={m}>
                    {m}
                  </option>
                ))}
              </select>,
            )}
          </div>
          <div className="grid grid-cols-3 gap-3">
            <div className="col-span-2">
              {field(
                "host",
                "Host",
                <Input id="conn-host" value={values.host} onChange={(e) => set("host", e.target.value)} {...aria("host")} />,
              )}
            </div>
            {field(
              "port",
              "Port",
              <Input
                id="conn-port"
                inputMode="numeric"
                placeholder={values.db_type === "postgres" ? "5432" : "3306"}
                value={values.port}
                onChange={(e) => set("port", e.target.value)}
                {...aria("port")}
              />,
            )}
          </div>
          {field(
            "username",
            "Username",
            <Input
              id="conn-username"
              autoComplete="off"
              value={values.username}
              onChange={(e) => set("username", e.target.value)}
              {...aria("username")}
            />,
          )}
          {field(
            "password",
            "Password",
            <Input
              id="conn-password"
              type="password"
              autoComplete="new-password"
              value={values.password}
              onChange={(e) => set("password", e.target.value)}
              {...aria("password")}
            />,
            mustReenterPassword
              ? "The stored password cannot be decrypted; enter it again."
              : isEdit
                ? "Leave blank to keep the current password."
                : undefined,
          )}
          {field(
            "database_name",
            "Database name",
            <Input
              id="conn-database_name"
              value={values.database_name}
              onChange={(e) => set("database_name", e.target.value)}
              {...aria("database_name")}
            />,
          )}
          {field(
            "tool_dir",
            "Tool directory (optional)",
            <Input
              id="conn-tool_dir"
              placeholder="Absolute path to pg_dump / mysqldump"
              value={values.tool_dir}
              onChange={(e) => set("tool_dir", e.target.value)}
              {...aria("tool_dir")}
            />,
          )}
          <div className="grid grid-cols-2 items-end gap-3">
            <div className="flex items-center gap-2 pb-2">
              <input
                id="conn-health_enabled"
                type="checkbox"
                className="size-4"
                checked={values.health_enabled}
                onChange={(e) => set("health_enabled", e.target.checked)}
              />
              <Label htmlFor="conn-health_enabled">Health monitoring</Label>
            </div>
            {field(
              "health_interval_seconds",
              "Check interval (seconds)",
              <Input
                id="conn-health_interval_seconds"
                inputMode="numeric"
                value={values.health_interval_seconds}
                onChange={(e) => set("health_interval_seconds", e.target.value)}
                {...aria("health_interval_seconds")}
              />,
            )}
          </div>

          {test.data && (
            <div role="status" className="flex flex-wrap items-center gap-2 rounded-md border p-2 text-sm">
              <StatusBadge status={test.data.status} />
              {test.data.message && <span>{test.data.message}</span>}
              <span className="text-slate-500">{test.data.latency_ms} ms</span>
            </div>
          )}
          {test.error && (
            <p role="alert" className="text-sm text-red-600">
              Test failed: {(test.error as Error).message}
            </p>
          )}
          {save.error && (
            <p role="alert" className="text-sm text-red-600">
              {(save.error as Error).message}
            </p>
          )}

          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose} disabled={save.isPending}>
              Cancel
            </Button>
            <Button type="button" variant="secondary" onClick={runTest} disabled={busy}>
              {test.isPending ? "Testing…" : "Test connection"}
            </Button>
            <Button type="submit" disabled={busy}>
              {save.isPending ? "Saving…" : "Save"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

import { useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { z } from "zod";
import {
  ApiError,
  JOB_LIMITS,
  RETENTION_MAX_DELETES_PER_RUN,
  api,
  errorMessage,
  type Connection,
  type FilesConfig,
  type Job,
  type JobInput,
  type RetentionCandidate,
  type RetentionResult,
  type StorageAccount,
} from "@/lib/api";
import { DEFAULT_TIME, SCHEDULE_PRESETS, cronError, defaultTimeZone, describeCron, isValidTimeZone, presetFromCron, type PresetId } from "@/lib/cron";
import { PROVIDERS } from "@/lib/providers";
import { Button, buttonVariants } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Textarea } from "@/components/ui/textarea";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";

type JobType = "database" | "files";

interface FormValues {
  name: string;
  description: string;
  job_type: JobType;
  connection_id: string;
  paths: string;
  include: string;
  exclude: string;
  include_hidden: boolean;
  symlinks: "skip" | "follow";
  fail_on_read_error: boolean;
  /** Selected account ids, in selection order. */
  destinations: string[];
  remoteDirs: Record<string, string>;
  preset: PresetId;
  time: string;
  custom: string;
  timezone: string;
  zip_level: string;
  allow_overlap: boolean;
  keep_last: string;
  keep_days: string;
  enabled: boolean;
}
type Errors = Record<string, string>;

/** Sections of the wizard and the error keys that belong to each (for the per-step status). */
const STEPS = [
  { id: "source", title: "1. Basics and source", keys: ["name", "description", "connection_id", "paths", "include", "exclude"] },
  { id: "destinations", title: "2. Destinations", keys: ["destinations", "remote_dir:"] },
  { id: "schedule", title: "3. When to run, retention and options", keys: ["time", "custom", "timezone", "keep_last", "keep_days"] },
] as const;

const lines = (s: string) =>
  s
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter((l) => l !== "");
// Backend checks filepath.IsAbs on the server OS; accept POSIX and Windows forms here.
const isAbsPath = (p: string) => /^(\/|[A-Za-z]:[\\/]|\\\\)/.test(p);
const hasControl = (s: string) => /[\u0000-\u001f\u007f]/.test(s);
const runeLen = (s: string) => [...s].length;

const optionalInt = (label: string, max: number) =>
  z
    .string()
    .trim()
    .refine((v) => v === "" || (/^\d+$/.test(v) && Number(v) >= 1 && Number(v) <= max), `${label} must be a whole number between 1 and ${max}`);

const schema = z.object({
  name: z
    .string()
    .trim()
    .refine((v) => runeLen(v) >= 1, "Job name is required")
    .refine((v) => runeLen(v) <= JOB_LIMITS.maxName, `Job name must be at most ${JOB_LIMITS.maxName} characters`)
    .refine((v) => !hasControl(v), "Job name contains control characters"),
  description: z.string().refine((v) => runeLen(v.trim()) <= JOB_LIMITS.maxDescription, `Description must be at most ${JOB_LIMITS.maxDescription} characters`),
  keep_last: optionalInt("Keep last", JOB_LIMITS.maxKeepLast),
  keep_days: optionalInt("Keep days", JOB_LIMITS.maxKeepDays),
});

/** Mirrors storage.CleanPrefix (internal/storage/storage.go) as applied by jobs.normalize. */
function remoteDirError(raw: string): string | null {
  const d = raw.trim();
  if (d === "") return null;
  if (d.startsWith("/")) return "Remote folder must be relative (no leading /); leave it empty for the account root";
  if (d.includes("\\")) return "Use / to separate folders";
  if (hasControl(d)) return "Remote folder contains control characters";
  const segs = d.replace(/\/+$/, "").split("/");
  if (segs.some((s) => s === "" || s === "." || s === "..")) return "Remote folder must be a clean path (no empty, . or .. parts)";
  return null;
}

function validate(v: FormValues): Errors {
  const errors: Errors = {};
  const res = schema.safeParse(v);
  if (!res.success) for (const issue of res.error.issues) errors[String(issue.path[0])] ??= issue.message;
  if (v.job_type === "database") {
    if (!v.connection_id) errors.connection_id = "Choose the database to back up";
  } else {
    const paths = lines(v.paths);
    if (paths.length === 0) errors.paths = "Add at least one path";
    else {
      const rel = paths.find((p) => !isAbsPath(p));
      if (rel) errors.paths = `Path "${rel}" must be absolute`;
    }
  }
  if (v.destinations.length === 0) errors.destinations = "Select at least one destination";
  else if (v.destinations.length > JOB_LIMITS.maxDestinations) errors.destinations = `At most ${JOB_LIMITS.maxDestinations} destinations are allowed`;
  for (const id of v.destinations) {
    const msg = remoteDirError(v.remoteDirs[id] ?? "");
    if (msg) errors[`remote_dir:${id}`] = msg;
  }
  const preset = SCHEDULE_PRESETS.find((p) => p.id === v.preset)!;
  if (preset.needsTime && !/^([01]\d|2[0-3]):[0-5]\d$/.test(v.time)) errors.time = "Enter a time (HH:MM)";
  if (v.preset === "custom") {
    const msg = cronError(v.custom);
    if (msg) errors.custom = msg;
  }
  if (!isValidTimeZone(v.timezone)) errors.timezone = `Unknown timezone "${v.timezone.trim()}"; use an IANA name such as Asia/Jakarta or UTC`;
  return errors;
}

function scheduleCron(v: FormValues): string {
  if (v.preset === "custom") return v.custom.trim();
  return SCHEDULE_PRESETS.find((p) => p.id === v.preset)!.cron(v.time);
}

function toInput(v: FormValues): JobInput {
  const out: JobInput = {
    name: v.name.trim(),
    description: v.description.trim(),
    job_type: v.job_type,
    zip_level: Number(v.zip_level),
    schedule_cron: scheduleCron(v),
    timezone: v.timezone.trim(),
    allow_overlap: v.allow_overlap,
    retention_keep_last: v.keep_last.trim() === "" ? null : Number(v.keep_last),
    retention_keep_days: v.keep_days.trim() === "" ? null : Number(v.keep_days),
    enabled: v.enabled,
    destinations: v.destinations.map((id) => ({ account_id: id, remote_dir: (v.remoteDirs[id] ?? "").trim() })),
  };
  if (v.job_type === "database") out.connection_id = v.connection_id;
  else {
    const cfg: FilesConfig = {
      paths: lines(v.paths),
      include: lines(v.include),
      exclude: lines(v.exclude),
      include_hidden: v.include_hidden,
      symlinks: v.symlinks,
      fail_on_read_error: v.fail_on_read_error,
    };
    out.files_config = cfg;
  }
  return out;
}

function initialValues(j: Job | null): FormValues {
  const sched = presetFromCron(j?.schedule_cron ?? "");
  const fc = (j?.files_config ?? null) as Partial<FilesConfig> | null;
  const remoteDirs: Record<string, string> = {};
  for (const d of j?.destinations ?? []) remoteDirs[d.account_id] = d.remote_dir;
  return {
    name: j?.name ?? "",
    description: j?.description ?? "",
    job_type: j?.job_type ?? "database",
    connection_id: j?.connection_id ?? "",
    paths: (fc?.paths ?? []).join("\n"),
    include: (fc?.include ?? []).join("\n"),
    exclude: (fc?.exclude ?? []).join("\n"),
    include_hidden: fc?.include_hidden ?? true,
    symlinks: fc?.symlinks === "follow" ? "follow" : "skip",
    fail_on_read_error: fc?.fail_on_read_error ?? false,
    destinations: (j?.destinations ?? []).map((d) => d.account_id),
    remoteDirs,
    // New jobs start as a daily 02:00 backup; edits restore the saved schedule.
    ...(j ? sched : { preset: "daily" as PresetId, time: DEFAULT_TIME, custom: "" }),
    timezone: j?.timezone ?? defaultTimeZone(),
    zip_level: String(j?.zip_level ?? 6),
    allow_overlap: j?.allow_overlap ?? false,
    keep_last: j?.retention_keep_last != null ? String(j.retention_keep_last) : "",
    keep_days: j?.retention_keep_days != null ? String(j.retention_keep_days) : "",
    enabled: j?.enabled ?? true,
  };
}

const selectClass =
  "h-8 w-full rounded-lg border border-input bg-transparent px-2.5 text-sm outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50 aria-invalid:border-destructive";

function retentionText(keepLast: string, keepDays: string): string {
  const parts: string[] = [];
  if (keepLast.trim()) parts.push(`keep the last ${keepLast.trim()}`);
  if (keepDays.trim()) parts.push(`keep ${keepDays.trim()} days`);
  return parts.length ? parts.join(" and ") + " (per destination)" : "Keep everything";
}

/** Normalises an optional whole-number input for comparison with the saved value ("" = no limit). */
const normInt = (v: string) => (v.trim() === "" ? "" : String(Number(v.trim())));

function JobForm({
  job,
  savedJob,
  connections,
  accounts,
}: {
  /** Snapshot the form is seeded from (fetched fresh after mount, never re-seeded). */
  job: Job | null;
  /** Latest server copy, for the retention panel. */
  savedJob: Job | null;
  connections: Connection[];
  accounts: StorageAccount[];
}) {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const isEdit = job !== null;
  const [values, setValues] = useState<FormValues>(() => initialValues(job));
  const [errors, setErrors] = useState<Errors>({});
  const formRef = useRef<HTMLFormElement>(null);

  const save = useMutation({
    mutationFn: (input: JobInput) => (isEdit ? api.put<Job>(`/jobs/${job.id}`, input) : api.post<Job>("/jobs", input)),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["jobs"] });
      void qc.invalidateQueries({ queryKey: ["dashboard"] });
      navigate("/jobs");
    },
  });

  function set<K extends keyof FormValues>(field: K, value: FormValues[K]) {
    setValues((v) => ({ ...v, [field]: value }));
  }
  function toggleDestination(id: string, on: boolean) {
    setValues((v) => ({ ...v, destinations: on ? [...v.destinations.filter((x) => x !== id), id] : v.destinations.filter((x) => x !== id) }));
  }

  function onSubmit(e: FormEvent) {
    e.preventDefault();
    if (save.isPending) return;
    const errs = validate(values);
    setErrors(errs);
    if (Object.keys(errs).length > 0) {
      // Move focus to the first invalid control so keyboard and screen reader users land on the problem.
      requestAnimationFrame(() => formRef.current?.querySelector<HTMLElement>("[aria-invalid='true']")?.focus());
      return;
    }
    save.mutate(toInput(values));
  }

  const aria = (key: string) => ({
    "aria-invalid": errors[key] ? true : undefined,
    "aria-describedby": errors[key] ? `job-${key.replace(":", "-")}-error` : undefined,
  });
  const err = (key: string) =>
    errors[key] ? (
      <p id={`job-${key.replace(":", "-")}-error`} className="text-sm text-red-600">
        {errors[key]}
      </p>
    ) : null;
  const field = (id: string, label: string, control: ReactNode, errKey: string, hint?: string) => (
    <div className="space-y-1.5">
      <Label htmlFor={id}>{label}</Label>
      {control}
      {hint && (
        <p id={`${id}-hint`} className="text-xs text-slate-500">
          {hint}
        </p>
      )}
      {err(errKey)}
    </div>
  );
  const stepIssues = (keys: readonly string[]) => Object.keys(errors).filter((k) => keys.some((p) => (p.endsWith(":") ? k.startsWith(p) : k === p))).length;
  const stepHeader = (s: (typeof STEPS)[number]) => {
    const n = stepIssues(s.keys);
    return (
      <legend className="flex items-center gap-2 text-base font-semibold">
        {s.title}
        {n > 0 && <span className="rounded bg-red-100 px-1.5 py-0.5 text-xs font-medium text-red-700">{n === 1 ? "1 problem" : `${n} problems`}</span>}
      </legend>
    );
  };

  const preset = SCHEDULE_PRESETS.find((p) => p.id === values.preset)!;
  const cron = scheduleCron(values);
  const accountName = (id: string) => accounts.find((a) => a.id === id)?.name ?? id;
  const connName = connections.find((c) => c.id === values.connection_id)?.name;
  const issueCount = Object.keys(errors).length;

  const saved = savedJob ?? job;
  const retentionUnsaved =
    saved !== null &&
    (normInt(values.keep_last) !== normInt(String(saved.retention_keep_last ?? "")) ||
      normInt(values.keep_days) !== normInt(String(saved.retention_keep_days ?? "")));

  return (
    <>
    <form ref={formRef} noValidate onSubmit={onSubmit} className="space-y-6">
      <fieldset className="space-y-4 rounded-lg border bg-white p-4">
        {stepHeader(STEPS[0])}
        {field(
          "job-name",
          "Job name",
          <Input id="job-name" value={values.name} maxLength={JOB_LIMITS.maxName * 2} onChange={(e) => set("name", e.target.value)} {...aria("name")} />,
          "name",
        )}
        {field(
          "job-description",
          "Description (optional)",
          <Textarea id="job-description" rows={2} value={values.description} onChange={(e) => set("description", e.target.value)} {...aria("description")} />,
          "description",
        )}
        {field(
          "job-type",
          "Backup type",
          <select id="job-type" className={selectClass} value={values.job_type} onChange={(e) => set("job_type", e.target.value as JobType)}>
            <option value="database">Database dump</option>
            <option value="files">Files and folders</option>
          </select>,
          "job_type",
        )}
        {values.job_type === "database" ? (
          connections.length === 0 ? (
            <p className="text-sm text-amber-700">
              No database connections yet.{" "}
              <Link to="/connections" className="underline">
                Add a database connection
              </Link>{" "}
              first.
            </p>
          ) : (
            field(
              "job-connection",
              "Database",
              <select
                id="job-connection"
                className={selectClass}
                value={values.connection_id}
                onChange={(e) => set("connection_id", e.target.value)}
                {...aria("connection_id")}
              >
                <option value="">Choose a connection…</option>
                {connections.map((c) => (
                  <option key={c.id} value={c.id}>
                    {c.name} ({c.db_type})
                  </option>
                ))}
              </select>,
              "connection_id",
            )
          )
        ) : (
          <>
            {field(
              "job-paths",
              "Paths",
              <Textarea
                id="job-paths"
                rows={3}
                value={values.paths}
                placeholder={"/var/www\nC:\\Data"}
                onChange={(e) => set("paths", e.target.value)}
                {...aria("paths")}
                aria-describedby={[errors.paths ? "job-paths-error" : "", "job-paths-hint"].filter(Boolean).join(" ")}
              />,
              "paths",
              "One absolute path per line, on the machine running Vaultory.",
            )}
            {field(
              "job-include",
              "Include patterns (optional)",
              <Textarea id="job-include" rows={2} value={values.include} placeholder="*.sql" onChange={(e) => set("include", e.target.value)} {...aria("include")} />,
              "include",
              "Glob patterns, one per line. When set, only matching files are backed up.",
            )}
            {field(
              "job-exclude",
              "Exclude patterns (optional)",
              <Textarea id="job-exclude" rows={2} value={values.exclude} placeholder="*.tmp" onChange={(e) => set("exclude", e.target.value)} {...aria("exclude")} />,
              "exclude",
              "Glob patterns, one per line.",
            )}
            <div className="flex flex-wrap gap-x-6 gap-y-2 text-sm">
              <label className="flex items-center gap-2">
                <input type="checkbox" checked={values.include_hidden} onChange={(e) => set("include_hidden", e.target.checked)} />
                Include hidden files
              </label>
              <label className="flex items-center gap-2">
                <input type="checkbox" checked={values.symlinks === "follow"} onChange={(e) => set("symlinks", e.target.checked ? "follow" : "skip")} />
                Follow symlinks to files
              </label>
              <label className="flex items-center gap-2">
                <input type="checkbox" checked={values.fail_on_read_error} onChange={(e) => set("fail_on_read_error", e.target.checked)} />
                Fail on unreadable files
              </label>
            </div>
          </>
        )}
      </fieldset>

      <fieldset className="space-y-3 rounded-lg border bg-white p-4" aria-describedby={errors.destinations ? "job-destinations-error" : undefined}>
        {stepHeader(STEPS[1])}
        {accounts.length === 0 ? (
          <p className="text-sm text-amber-700">
            No storage accounts yet.{" "}
            <Link to="/storage" className="underline">
              Add a storage account
            </Link>{" "}
            first.
          </p>
        ) : (
          <ul className="divide-y rounded-md border">
            {accounts.map((a) => {
              const checked = values.destinations.includes(a.id);
              const key = `remote_dir:${a.id}`;
              return (
                <li key={a.id} className="space-y-2 p-3">
                  <label className="flex items-center gap-2 text-sm">
                    <input type="checkbox" checked={checked} onChange={(e) => toggleDestination(a.id, e.target.checked)} />
                    <span className="font-medium">{a.name}</span>
                    <span className="text-xs text-slate-500">{PROVIDERS[a.provider]?.label ?? a.provider}</span>
                  </label>
                  {checked && (
                    <div className="space-y-1 pl-6">
                      <Label htmlFor={`job-remote-${a.id}`} className="text-xs font-normal text-slate-600">
                        Remote folder for {a.name} (optional)
                      </Label>
                      <Input
                        id={`job-remote-${a.id}`}
                        value={values.remoteDirs[a.id] ?? ""}
                        placeholder="e.g. backups/nightly — empty = account root"
                        onChange={(e) => set("remoteDirs", { ...values.remoteDirs, [a.id]: e.target.value })}
                        {...aria(key)}
                      />
                      {err(key)}
                    </div>
                  )}
                </li>
              );
            })}
          </ul>
        )}
        {err("destinations")}
      </fieldset>

      <fieldset className="space-y-4 rounded-lg border bg-white p-4">
        {stepHeader(STEPS[2])}
        <div className="grid gap-4 sm:grid-cols-3">
          {field(
            "job-schedule",
            "Schedule",
            <select id="job-schedule" className={selectClass} value={values.preset} onChange={(e) => set("preset", e.target.value as PresetId)}>
              {SCHEDULE_PRESETS.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.label}
                </option>
              ))}
            </select>,
            "preset",
          )}
          {preset.needsTime &&
            field("job-time", "Time", <Input id="job-time" type="time" value={values.time} onChange={(e) => set("time", e.target.value)} {...aria("time")} />, "time")}
          {values.preset === "custom" &&
            field(
              "job-cron",
              "Cron expression",
              <Input
                id="job-cron"
                value={values.custom}
                placeholder="*/30 * * * 1-5"
                spellCheck={false}
                onChange={(e) => set("custom", e.target.value)}
                {...aria("custom")}
                aria-describedby={[errors.custom ? "job-custom-error" : "", "job-cron-hint"].filter(Boolean).join(" ")}
              />,
              "custom",
              "minute hour day-of-month month day-of-week, or @daily, @hourly, @every 6h",
            )}
          {field(
            "job-timezone",
            "Zone",
            <Input
              id="job-timezone"
              value={values.timezone}
              spellCheck={false}
              onChange={(e) => set("timezone", e.target.value)}
              {...aria("timezone")}
              aria-describedby={[errors.timezone ? "job-timezone-error" : "", "job-timezone-hint"].filter(Boolean).join(" ")}
            />,
            "timezone",
            "IANA time zone the schedule runs in, e.g. Asia/Jakarta or UTC.",
          )}
        </div>
        <p className="text-sm text-slate-600" aria-live="polite">
          Runs: <span className="font-medium">{describeCron(cron)}</span>
          {cron && <span className="text-slate-500"> ({values.timezone.trim() || "UTC"})</span>}
        </p>
        <div className="grid gap-4 sm:grid-cols-3">
          {field(
            "job-keep-last",
            "Keep last (optional)",
            <Input id="job-keep-last" inputMode="numeric" value={values.keep_last} onChange={(e) => set("keep_last", e.target.value)} {...aria("keep_last")} />,
            "keep_last",
            "Number of newest backups kept per destination. Empty = no limit.",
          )}
          {field(
            "job-keep-days",
            "Keep days (optional)",
            <Input id="job-keep-days" inputMode="numeric" value={values.keep_days} onChange={(e) => set("keep_days", e.target.value)} {...aria("keep_days")} />,
            "keep_days",
            "Delete backups older than this many days. Empty = no limit.",
          )}
          {field(
            "job-zip",
            "Compression level",
            <select id="job-zip" className={selectClass} value={values.zip_level} onChange={(e) => set("zip_level", e.target.value)}>
              {Array.from({ length: 10 }, (_, i) => (
                <option key={i} value={String(i)}>
                  {i === 0 ? "0 (store only)" : i === 9 ? "9 (smallest)" : i === 6 ? "6 (default)" : String(i)}
                </option>
              ))}
            </select>,
            "zip_level",
          )}
        </div>
        <div className="flex flex-wrap gap-x-6 gap-y-2 text-sm">
          <label className="flex items-center gap-2">
            <input type="checkbox" checked={values.allow_overlap} onChange={(e) => set("allow_overlap", e.target.checked)} />
            Allow overlapping runs
          </label>
          <label className="flex items-center gap-2">
            <input type="checkbox" checked={values.enabled} onChange={(e) => set("enabled", e.target.checked)} />
            Enabled (runs automatically)
          </label>
        </div>
      </fieldset>

      <section aria-labelledby="job-review-title" className="space-y-3 rounded-lg border bg-white p-4">
        <h2 id="job-review-title" className="text-base font-semibold">
          4. Review
        </h2>
        <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-1 text-sm">
          <dt className="text-slate-500">Source</dt>
          <dd>
            {values.job_type === "database"
              ? connName
                ? `Database ${connName}`
                : "No database selected"
              : `${lines(values.paths).length} path(s)`}
          </dd>
          <dt className="text-slate-500">Destinations</dt>
          <dd>{values.destinations.length ? values.destinations.map(accountName).join(", ") : "None selected"}</dd>
          <dt className="text-slate-500">Schedule</dt>
          <dd>
            {describeCron(cron)}
            {cron && ` (${values.timezone.trim() || "UTC"})`}
            {!values.enabled && " — disabled"}
          </dd>
          <dt className="text-slate-500">Retention</dt>
          <dd>{retentionText(values.keep_last, values.keep_days)}</dd>
        </dl>
        {issueCount > 0 && (
          <p role="alert" className="text-sm text-red-600">
            Fix the {issueCount === 1 ? "problem" : `${issueCount} problems`} highlighted above before saving.
          </p>
        )}
        {save.error && (
          <p role="alert" className="text-sm text-red-600">
            Could not save the job: {errorMessage(save.error)}
          </p>
        )}
        <div className="flex gap-2">
          <Button type="submit" disabled={save.isPending}>
            {save.isPending ? "Saving…" : "Save job"}
          </Button>
          <Link to="/jobs" className={buttonVariants({ variant: "outline" })}>
            Cancel
          </Link>
        </div>
      </section>
    </form>
    {saved && <RetentionPanel job={saved} unsaved={retentionUnsaved} />}
    </>
  );
}

function RetentionPanel({ job, unsaved }: { job: Job; unsaved: boolean }) {
  const qc = useQueryClient();
  const [requested, setRequested] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [result, setResult] = useState<RetentionResult | null>(null);
  const previewKey = ["jobs", job.id, "retention-preview"];
  const preview = useQuery({
    queryKey: previewKey,
    queryFn: () => api.get<RetentionCandidate[]>(`/jobs/${job.id}/retention-preview`),
    enabled: requested,
    staleTime: 0,
    gcTime: 0,
  });
  const apply = useMutation({
    mutationFn: () => api.post<RetentionResult>(`/jobs/${job.id}/retention-apply`),
    onSuccess: (r) => setResult({ deleted: r?.deleted ?? 0, errors: Array.isArray(r?.errors) ? r.errors : [] }),
    onSettled: () => {
      // Whatever happened (even a failure part-way), the old preview no longer describes the remote state:
      // drop it so applying again requires a fresh preview.
      setConfirming(false);
      setRequested(false);
      qc.removeQueries({ queryKey: previewKey });
      void qc.invalidateQueries({ queryKey: ["dashboard"] });
      void qc.invalidateQueries({ queryKey: ["executions"] });
      void qc.invalidateQueries({ queryKey: ["execution"] });
    },
  });

  const hasPolicy = job.retention_keep_last != null || job.retention_keep_days != null;
  const items = requested ? preview.data : undefined;
  const toDelete = items ? Math.min(items.length, RETENTION_MAX_DELETES_PER_RUN) : 0;
  const plural = (n: number) => `${n} backup ${n === 1 ? "object" : "objects"}`;

  return (
    <section aria-labelledby="retention-title" className="space-y-3 rounded-lg border bg-white p-4">
      <h2 id="retention-title" className="text-base font-semibold">
        Retention cleanup
      </h2>
      <p className="text-sm text-slate-600">
        Retention runs automatically after each successful backup. Each storage account also deletes backups older than
        its own retention (set on the Storage page; a job&apos;s keep days overrides it). You can preview and apply it now
        using the <b>saved</b> settings (this job: {hasPolicy ? retentionText(String(job.retention_keep_last ?? ""), String(job.retention_keep_days ?? "")) : "no own policy"}).
      </p>
      {unsaved && (
        <p className="rounded-md border border-amber-200 bg-amber-50 p-2 text-sm text-amber-800">
          You have unsaved retention changes above. Save the job before previewing or applying retention.
        </p>
      )}
      <Button
        type="button"
        variant="outline"
        disabled={unsaved || preview.isFetching || apply.isPending}
        onClick={() => {
          setResult(null);
          apply.reset();
          if (requested) void preview.refetch();
          else setRequested(true);
        }}
      >
        {preview.isFetching ? "Loading preview…" : "Preview retention"}
      </Button>
      {requested && preview.isError && (
        <p role="alert" className="text-sm text-red-600">
          Could not load the preview: {errorMessage(preview.error)}
        </p>
      )}
      {items && items.length === 0 && <p className="text-sm text-slate-600">Nothing to delete: all backups are within the policy.</p>}
      {items && items.length > 0 && (
        <div className="space-y-3">
          <p className="text-sm">
            {plural(items.length)} would be deleted from remote storage
            {items.length > RETENTION_MAX_DELETES_PER_RUN &&
              ` — one apply deletes at most the ${RETENTION_MAX_DELETES_PER_RUN} oldest; run it again for the rest`}
            .
          </p>
          <div className="max-h-72 overflow-auto rounded-md border">
            <table className="w-full text-left text-sm">
              <caption className="sr-only">Backups that would be deleted, oldest first</caption>
              <thead className="bg-slate-50 text-xs text-slate-500">
                <tr>
                  <th scope="col" className="p-2">Account</th>
                  <th scope="col" className="p-2">Object</th>
                  <th scope="col" className="p-2">Created</th>
                </tr>
              </thead>
              <tbody>
                {items.slice(0, RETENTION_MAX_DELETES_PER_RUN).map((c) => (
                  <tr key={c.destination_id} className="border-t">
                    <td className="p-2">{c.account_name}</td>
                    <td className="p-2 font-mono text-xs break-all">{c.object_key}</td>
                    <td className="p-2 whitespace-nowrap">{new Date(c.created_at).toLocaleString()}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <Button type="button" variant="destructive" disabled={unsaved || apply.isPending || preview.isFetching} onClick={() => !unsaved && setConfirming(true)}>
            Apply retention now…
          </Button>
        </div>
      )}
      {result && (
        <div role="status" className="space-y-1 text-sm">
          <p className={result.errors.length ? "text-amber-700" : "text-green-700"}>
            Deleted {result.deleted === 1 ? "1 object" : `${result.deleted} objects`}
            {result.errors.length > 0 && ` with ${result.errors.length === 1 ? "1 error" : `${result.errors.length} errors`}`}.
          </p>
          {result.errors.length > 0 && (
            <ul className="list-disc pl-5 text-red-600">
              {result.errors.map((e, i) => (
                <li key={i}>{e}</li>
              ))}
            </ul>
          )}
        </div>
      )}
      {apply.isError && (
        <p role="alert" className="text-sm text-red-600">
          Retention apply failed: {errorMessage(apply.error)}. Some objects may already have been deleted; preview again to see what is left.
        </p>
      )}
      {confirming && (
        <Dialog open onOpenChange={(open) => !open && !apply.isPending && setConfirming(false)}>
          <DialogContent>
            <DialogHeader>
              <DialogTitle>Delete old backups</DialogTitle>
              <DialogDescription>
                Permanently delete {plural(toDelete)} of <b>{job.name}</b> from remote storage? This cannot be undone.
              </DialogDescription>
            </DialogHeader>
            <DialogFooter>
              <Button type="button" variant="outline" disabled={apply.isPending} onClick={() => setConfirming(false)}>
                Keep them
              </Button>
              <Button type="button" variant="destructive" disabled={apply.isPending} onClick={() => !apply.isPending && apply.mutate()}>
                {apply.isPending ? "Deleting…" : `Delete ${toDelete === 1 ? "1 object" : `${toDelete} objects`}`}
              </Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>
      )}
    </section>
  );
}

export default function JobWizard() {
  const { id } = useParams();
  const isEdit = id !== undefined;
  const conns = useQuery({ queryKey: ["connections"], queryFn: () => api.get<Connection[]>("/connections") });
  const accs = useQuery({ queryKey: ["storage-accounts"], queryFn: () => api.get<StorageAccount[]>("/storage-accounts") });
  // Always refetch on mount: a cached copy may predate changes made elsewhere (e.g. the enabled toggle on the
  // Jobs list), and the form submits a full PUT, so seeding it from stale data would silently revert them.
  const job = useQuery({ queryKey: ["jobs", id], queryFn: () => api.get<Job>(`/jobs/${id}`), enabled: isEdit, refetchOnMount: "always" });
  const [seed, setSeed] = useState<Job | null>(null);
  // Only a successful fetch made since mount may seed the form: after a failed refetch, job.data is still the
  // stale cached copy.
  const freshJob = job.isSuccess && job.isFetchedAfterMount && !job.isFetching ? job.data : undefined;
  // Ignore a seed left over from another job when navigating between /jobs/:id routes.
  const current = seed && seed.id === id ? seed : null;
  useEffect(() => {
    // Seed once per job; later refetches must not overwrite what the user is typing.
    if (isEdit && !current && freshJob && freshJob.id === id) setSeed(freshJob);
  }, [isEdit, current, freshJob, id]);

  const title = <h1 className="text-xl font-semibold">{isEdit ? "Edit job" : "New job"}</h1>;
  // Once seeded, a failed background refetch must not throw away what the user is typing.
  if (isEdit && job.isError && !current) {
    const gone = job.error instanceof ApiError && job.error.status === 404;
    return (
      <div className="space-y-4">
        {title}
        <p role="alert" className="text-sm text-red-600">
          {gone ? "Job not found: it may have been deleted." : `Could not load the job: ${errorMessage(job.error)}`}
        </p>
        <Link to="/jobs" className="text-sm underline">
          Back to jobs
        </Link>
      </div>
    );
  }
  const loadError = conns.error ?? accs.error;
  if (loadError) {
    return (
      <div className="space-y-4">
        {title}
        <p role="alert" className="text-sm text-red-600">
          Could not load connections or storage accounts: {errorMessage(loadError)}
        </p>
      </div>
    );
  }
  if (!conns.data || !accs.data || (isEdit && !current)) {
    return (
      <div className="space-y-4">
        {title}
        <div role="status" className="text-sm text-slate-500">
          Loading…
        </div>
      </div>
    );
  }
  return (
    <div className="space-y-6">
      {title}
      {isEdit && job.isError && (
        <p role="status" className="text-sm text-amber-700">
          Could not refresh the job: {errorMessage(job.error)}. The form shows the copy loaded earlier.
        </p>
      )}
      <JobForm
        key={id ?? "new"}
        job={isEdit ? current : null}
        savedJob={isEdit ? (job.data ?? current) : null}
        connections={conns.data}
        accounts={accs.data}
      />
    </div>
  );
}

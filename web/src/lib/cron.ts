/**
 * Schedule helpers for the job wizard. The backend (internal/jobs/validate.go ValidateCron) parses schedules with
 * robfig/cron using Minute|Hour|Dom|Month|Dow|Descriptor: standard 5-field expressions (names like MON/JAN allowed)
 * plus descriptors (@yearly, @annually, @monthly, @weekly, @daily, @midnight, @hourly, @every <duration>).
 * No seconds field, no TZ=/CRON_TZ= prefix (the job's timezone field is used), @every must be >= 1 minute.
 * cronError is only a fast client-side check; the backend stays authoritative (422 with its message).
 */
export type PresetId = "manual" | "hourly" | "daily" | "weekly" | "custom";

export interface Preset {
  id: PresetId;
  label: string;
  needsTime: boolean;
  cron: (hhmm: string) => string;
}

function hm(hhmm: string): [number, number] {
  const [h, m] = hhmm.split(":").map(Number);
  return [Number.isFinite(h) ? h : 0, Number.isFinite(m) ? m : 0];
}

export const SCHEDULE_PRESETS: Preset[] = [
  { id: "manual", label: "Manual only", needsTime: false, cron: () => "" },
  { id: "hourly", label: "Every hour", needsTime: false, cron: () => "0 * * * *" },
  { id: "daily", label: "Daily", needsTime: true, cron: (t) => { const [h, m] = hm(t); return `${m} ${h} * * *`; } },
  { id: "weekly", label: "Weekly (Sunday)", needsTime: true, cron: (t) => { const [h, m] = hm(t); return `${m} ${h} * * 0`; } },
  { id: "custom", label: "Custom cron", needsTime: false, cron: () => "" },
];

export const DEFAULT_TIME = "02:00";
const DAYS = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"];

const pad = (n: number) => String(n).padStart(2, "0");
const minuteOk = (s: string) => /^\d{1,2}$/.test(s) && Number(s) <= 59;
const hourOk = (s: string) => /^\d{1,2}$/.test(s) && Number(s) <= 23;

/** Splits "m h dom mon dow" into fields when it is a plain 5-field expression. */
function fields(expr: string): string[] | null {
  const f = expr.trim().split(/\s+/);
  return f.length === 5 ? f : null;
}

export function describeCron(expr: string): string {
  const e = expr.trim();
  if (!e) return "Manual only";
  switch (e) {
    case "@hourly":
      return "Every hour";
    case "@daily":
    case "@midnight":
      return "Daily at 00:00";
    case "@weekly":
      return "Weekly on Sunday at 00:00";
    case "@monthly":
      return "Monthly on day 1 at 00:00";
    case "@yearly":
    case "@annually":
      return "Yearly on 1 January at 00:00";
  }
  if (e.startsWith("@every ")) return `Every ${e.slice("@every ".length)}`;
  const f = fields(e);
  if (!f) return e;
  const [m, h, dom, mon, dow] = f;
  if (dom !== "*" || mon !== "*") return e;
  if (h === "*" && dow === "*" && minuteOk(m)) return Number(m) === 0 ? "Every hour" : `Every hour at minute ${Number(m)}`;
  if (!minuteOk(m) || !hourOk(h)) return e;
  const at = `${pad(Number(h))}:${pad(Number(m))}`;
  if (dow === "*") return `Daily at ${at}`;
  if (/^[0-6]$/.test(dow)) return `Weekly on ${DAYS[Number(dow)]} at ${at}`;
  return e;
}

export interface ScheduleForm {
  preset: PresetId;
  time: string;
  custom: string;
}

/** Maps a saved schedule back onto the wizard controls (anything not produced by a preset becomes "custom"). */
export function presetFromCron(expr: string): ScheduleForm {
  const e = expr.trim();
  if (!e) return { preset: "manual", time: DEFAULT_TIME, custom: "" };
  if (e === "0 * * * *") return { preset: "hourly", time: DEFAULT_TIME, custom: "" };
  const f = fields(e);
  if (f && f[2] === "*" && f[3] === "*" && minuteOk(f[0]) && hourOk(f[1]) && (f[4] === "*" || f[4] === "0")) {
    const time = `${pad(Number(f[1]))}:${pad(Number(f[0]))}`;
    return { preset: f[4] === "*" ? "daily" : "weekly", time, custom: "" };
  }
  return { preset: "custom", time: DEFAULT_TIME, custom: e };
}

const DESCRIPTORS = new Set(["@yearly", "@annually", "@monthly", "@weekly", "@daily", "@midnight", "@hourly"]);
const UNIT_SECONDS: Record<string, number> = { ns: 1e-9, us: 1e-6, "µs": 1e-6, ms: 1e-3, s: 1, m: 60, h: 3600 };

/** Parses a Go duration ("1h30m", "90s") into seconds; null when it is not one. */
function goDurationSeconds(s: string): number | null {
  if (s === "0") return 0;
  const m = /^([+-]?)((?:(?:\d+\.?\d*|\.\d+)(?:ns|us|µs|μs|ms|s|m|h))+)$/.exec(s);
  if (!m) return null;
  let total = 0;
  for (const [, n, unit] of m[2].matchAll(/(\d+\.?\d*|\.\d+)(ns|us|µs|μs|ms|s|m|h)/g)) total += Number(n) * UNIT_SECONDS[unit === "μs" ? "µs" : unit];
  return m[1] === "-" ? -total : total;
}

interface FieldSpec {
  name: string;
  min: number;
  max: number;
  names?: Record<string, number>;
}
const MONTH_NAMES = Object.fromEntries(["jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"].map((n, i) => [n, i + 1]));
const DOW_NAMES = Object.fromEntries(["sun", "mon", "tue", "wed", "thu", "fri", "sat"].map((n, i) => [n, i]));
// Bounds of robfig/cron v3.0.1 (spec.go): note day-of-week is 0-6, so 7 is rejected.
const FIELD_SPECS: FieldSpec[] = [
  { name: "minute", min: 0, max: 59 },
  { name: "hour", min: 0, max: 23 },
  { name: "day of month", min: 1, max: 31 },
  { name: "month", min: 1, max: 12, names: MONTH_NAMES },
  { name: "day of week", min: 0, max: 6, names: DOW_NAMES },
];

function intOrName(s: string, spec: FieldSpec): number | null {
  const key = s.toLowerCase();
  // Own keys only: "constructor", "tostring" etc. must not resolve through Object.prototype.
  if (spec.names && Object.prototype.hasOwnProperty.call(spec.names, key)) return spec.names[key];
  return /^\d+$/.test(s) ? Number(s) : null;
}

/** Mirrors robfig getField/getRange: comma lists of *, ?, N, N-M, each with an optional /step. */
function fieldError(field: string, spec: FieldSpec): string | null {
  const bad = `Invalid ${spec.name} field "${field}"`;
  for (const expr of field.split(",").filter((x) => x !== "")) {
    const rangeAndStep = expr.split("/");
    if (rangeAndStep.length > 2) return bad;
    const lowHigh = rangeAndStep[0].split("-");
    let start: number;
    let end: number;
    if (lowHigh[0] === "*" || lowHigh[0] === "?") {
      if (lowHigh.length > 1) return bad;
      start = spec.min;
      end = spec.max;
    } else {
      if (lowHigh.length > 2) return bad;
      const a = intOrName(lowHigh[0], spec);
      const b = lowHigh.length === 2 ? intOrName(lowHigh[1], spec) : a;
      if (a === null || b === null) return bad;
      start = a;
      end = b;
    }
    if (rangeAndStep.length === 2) {
      if (!/^\d+$/.test(rangeAndStep[1]) || Number(rangeAndStep[1]) === 0) return `${bad}: step must be a positive number`;
      if (lowHigh.length === 1) end = spec.max; // "N/step" means "N-max/step"
    }
    if (start < spec.min || end > spec.max) return `${bad}: ${spec.name} must be between ${spec.min} and ${spec.max}`;
    if (start > end) return `${bad}: range start is after its end`;
  }
  return null;
}

/** Returns a message when the expression cannot be valid for the backend parser, otherwise null. */
export function cronError(expr: string): string | null {
  const e = expr.trim();
  if (!e) return "Cron expression is required";
  if (e.length > 100) return "Cron expression must be at most 100 characters";
  if (/^(CRON_)?TZ=/i.test(e)) return "Do not put TZ= in the expression; use the timezone field";
  if (e.startsWith("@")) {
    // robfig matches descriptors case-sensitively and expects exactly "@every " before a Go duration.
    if (DESCRIPTORS.has(e)) return null;
    if (!e.startsWith("@every ")) return "Unknown descriptor; use @hourly, @daily, @weekly, @monthly, @yearly or @every <duration> (lowercase)";
    const secs = goDurationSeconds(e.slice("@every ".length));
    if (secs === null) return "@every needs a duration such as 15m or 1h30m";
    if (secs < 60) return "The interval must be at least 1 minute";
    return null;
  }
  const f = e.split(/\s+/);
  if (f.length !== 5) return "Use 5 fields: minute hour day-of-month month day-of-week (no seconds)";
  for (let i = 0; i < 5; i++) {
    const msg = fieldError(f[i], FIELD_SPECS[i]);
    if (msg) return msg;
  }
  return null;
}

let supportedZones: Set<string> | null | undefined;
function supported(): Set<string> | null {
  if (supportedZones === undefined) {
    try {
      const fn = (Intl as unknown as { supportedValuesOf?: (k: string) => string[] }).supportedValuesOf;
      supportedZones = fn ? new Set(fn("timeZone")) : null;
    } catch {
      supportedZones = null;
    }
  }
  return supportedZones;
}

/**
 * IANA timezone names as Go's time.LoadLocation accepts them: exact case (the embedded tzdata lookup is
 * case-sensitive), no "Local", no numeric offsets such as +07:00 (Intl accepts those, Go does not).
 */
export function isValidTimeZone(tz: string): boolean {
  const t = tz.trim();
  if (!t || t.length > 64 || t === "Local" || !/^[A-Za-z][A-Za-z0-9_+\-/]*$/.test(t)) return false;
  if (t === "UTC") return true;
  let resolved: string;
  try {
    resolved = new Intl.DateTimeFormat("en", { timeZone: t }).resolvedOptions().timeZone;
  } catch {
    return false;
  }
  if (resolved === t || supported()?.has(t)) return true;
  // Intl canonicalises case ("asia/jakarta" -> "Asia/Jakarta"); Go would not find that file.
  if (resolved.toLowerCase() === t.toLowerCase()) return false;
  // A link name (e.g. Asia/Calcutta -> Asia/Kolkata): accept only the conventional capitalised spelling.
  return t.split("/").every((seg) => /^[A-Z]/.test(seg));
}

export function defaultTimeZone(): string {
  try {
    const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
    return tz && isValidTimeZone(tz) ? tz : "UTC";
  } catch {
    return "UTC";
  }
}

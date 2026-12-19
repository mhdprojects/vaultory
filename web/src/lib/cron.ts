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
  switch (e.toLowerCase()) {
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
  const every = /^@every\s+(\S+)$/i.exec(e);
  if (every) return `Every ${every[1]}`;
  const f = fields(e);
  if (!f) return e;
  const [m, h, dom, mon, dow] = f;
  if (dom !== "*" || mon !== "*") return e;
  if (h === "*" && dow === "*" && minuteOk(m)) return Number(m) === 0 ? "Every hour" : `Every hour at minute ${Number(m)}`;
  if (!minuteOk(m) || !hourOk(h)) return e;
  const at = `${pad(Number(h))}:${pad(Number(m))}`;
  if (dow === "*") return `Daily at ${at}`;
  if (/^[0-7]$/.test(dow)) return `Weekly on ${DAYS[Number(dow)]} at ${at}`;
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
  if (!/^(\d+(\.\d+)?(ns|us|µs|ms|s|m|h))+$/.test(s)) return null;
  let total = 0;
  for (const [, n, , unit] of s.matchAll(/(\d+(\.\d+)?)(ns|us|µs|ms|s|m|h)/g)) total += Number(n) * UNIT_SECONDS[unit];
  return total;
}

/** Returns a message when the expression cannot be valid for the backend parser, otherwise null. */
export function cronError(expr: string): string | null {
  const e = expr.trim();
  if (!e) return "Cron expression is required";
  if (e.length > 100) return "Cron expression must be at most 100 characters";
  if (/^(CRON_)?TZ=/i.test(e)) return "Do not put TZ= in the expression; use the timezone field";
  if (e.startsWith("@")) {
    if (DESCRIPTORS.has(e.toLowerCase())) return null;
    const every = /^@every\s+(\S+)$/i.exec(e);
    if (!every) return "Unknown descriptor; use @hourly, @daily, @weekly, @monthly, @yearly or @every <duration>";
    const secs = goDurationSeconds(every[1]);
    if (secs === null) return "@every needs a duration such as 15m or 1h30m";
    if (secs < 60) return "The interval must be at least 1 minute";
    return null;
  }
  const f = e.split(/\s+/);
  if (f.length !== 5) return "Use 5 fields: minute hour day-of-month month day-of-week (no seconds)";
  if (!f.every((x) => /^[0-9A-Za-z*?,/-]+$/.test(x))) return "Cron fields may only contain digits, names, * ? , / and -";
  return null;
}

/** IANA timezone names accepted by Go's time.LoadLocation (which also rejects "Local"). */
export function isValidTimeZone(tz: string): boolean {
  const t = tz.trim();
  if (!t || t.length > 64 || t.toLowerCase() === "local") return false;
  try {
    new Intl.DateTimeFormat("en", { timeZone: t });
    return true;
  } catch {
    return false;
  }
}

export function defaultTimeZone(): string {
  try {
    const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
    return tz && isValidTimeZone(tz) ? tz : "UTC";
  } catch {
    return "UTC";
  }
}

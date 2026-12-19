import { SCHEDULE_PRESETS, cronError, describeCron, isValidTimeZone, presetFromCron } from "./cron";

test("presets map to cron expressions", () => {
  expect(SCHEDULE_PRESETS.find((p) => p.id === "daily")!.cron("23:30")).toBe("30 23 * * *");
  expect(SCHEDULE_PRESETS.find((p) => p.id === "hourly")!.cron("")).toBe("0 * * * *");
  expect(SCHEDULE_PRESETS.find((p) => p.id === "weekly")!.cron("02:00")).toBe("0 2 * * 0");
});

test("describeCron recognises presets and falls back to the raw expression", () => {
  expect(describeCron("")).toBe("Manual only");
  expect(describeCron("30 23 * * *")).toBe("Daily at 23:30");
  expect(describeCron("0 * * * *")).toBe("Every hour");
  expect(describeCron("*/5 * * * 1-5")).toBe("*/5 * * * 1-5");
});

test("describeCron covers weekly schedules and descriptors", () => {
  expect(describeCron("0 2 * * 0")).toBe("Weekly on Sunday at 02:00");
  expect(describeCron("15 * * * *")).toBe("Every hour at minute 15");
  expect(describeCron("@daily")).toBe("Daily at 00:00");
  expect(describeCron("@every 6h")).toBe("Every 6h");
  // out-of-range values are not described as if they were valid
  expect(describeCron("75 23 * * *")).toBe("75 23 * * *");
});

test("presetFromCron maps saved expressions back to the form", () => {
  expect(presetFromCron("")).toEqual({ preset: "manual", time: "02:00", custom: "" });
  expect(presetFromCron("0 * * * *")).toEqual({ preset: "hourly", time: "02:00", custom: "" });
  expect(presetFromCron("30 23 * * *")).toEqual({ preset: "daily", time: "23:30", custom: "" });
  expect(presetFromCron("5 4 * * 0")).toEqual({ preset: "weekly", time: "04:05", custom: "" });
  expect(presetFromCron("*/5 * * * 1-5")).toEqual({ preset: "custom", time: "02:00", custom: "*/5 * * * 1-5" });
});

test("cronError mirrors the backend parser (5 fields or descriptor, no seconds, no TZ prefix)", () => {
  expect(cronError("*/5 * * * 1-5")).toBeNull();
  expect(cronError("0 2 * * MON")).toBeNull();
  expect(cronError("@weekly")).toBeNull();
  expect(cronError("@every 1h30m")).toBeNull();
  expect(cronError("")).toMatch(/required/i);
  expect(cronError("0 0 2 * * *")).toMatch(/5 fields/i);
  expect(cronError("CRON_TZ=UTC 0 2 * * *")).toMatch(/timezone/i);
  expect(cronError("@every 30s")).toMatch(/1 minute/i);
  expect(cronError("@sometimes")).not.toBeNull();
});

test("isValidTimeZone accepts IANA names only", () => {
  expect(isValidTimeZone("UTC")).toBe(true);
  expect(isValidTimeZone("Asia/Jakarta")).toBe(true);
  expect(isValidTimeZone("Local")).toBe(false);
  expect(isValidTimeZone("Mars/Base")).toBe(false);
  expect(isValidTimeZone("")).toBe(false);
});

test("cronError mirrors robfig/cron v3.0.1 strictly", () => {
  // descriptors are case-sensitive and @every takes exactly one space before a Go duration
  expect(cronError("@DAILY")).not.toBeNull();
  expect(cronError("@every  1h")).not.toBeNull();
  expect(cronError("@every 1x")).not.toBeNull();
  expect(cronError("@every 2m")).toBeNull();
  // numeric bounds: minute 0-59, hour 0-23, dom 1-31, month 1-12, dow 0-6 (7 is rejected by v3.0.1)
  expect(cronError("60 * * * *")).toMatch(/minute/i);
  expect(cronError("0 24 * * *")).toMatch(/hour/i);
  expect(cronError("0 0 0 * *")).toMatch(/day of month/i);
  expect(cronError("0 0 32 * *")).toMatch(/day of month/i);
  expect(cronError("0 0 * 13 *")).toMatch(/month/i);
  expect(cronError("0 0 * * 7")).toMatch(/day of week/i);
  expect(cronError("0 0 * * 5-2")).not.toBeNull();
  expect(cronError("*/0 * * * *")).not.toBeNull();
  expect(cronError("0 0 * * FOO")).not.toBeNull();
  // valid forms keep passing
  expect(cronError("0,30 8-18/2 1-15 jan-jun mon-fri")).toBeNull();
  expect(cronError("5/15 * ? * SUN")).toBeNull();
  expect(cronError("0 0 1 DEC *")).toBeNull();
});

test("isValidTimeZone requires the exact IANA spelling and rejects offsets", () => {
  expect(isValidTimeZone("asia/jakarta")).toBe(false);
  expect(isValidTimeZone("utc")).toBe(false);
  expect(isValidTimeZone("+07:00")).toBe(false);
  expect(isValidTimeZone("America/New_York")).toBe(true);
  expect(isValidTimeZone("Etc/GMT+7")).toBe(true);
});

test("cronError rejects Object.prototype names in month and day-of-week fields", () => {
  for (const name of ["constructor", "toString", "valueOf", "__proto__", "hasOwnProperty"]) {
    expect(cronError(`0 0 * ${name} *`)).toMatch(/month/i);
    expect(cronError(`0 0 * * ${name}`)).toMatch(/day of week/i);
  }
  expect(cronError("0 0 * jan mon")).toBeNull();
});

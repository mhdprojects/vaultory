import { formatBytes, formatDuration, relativeTime } from "./format";

test("formatBytes", () => {
  expect(formatBytes(0)).toBe("0 B");
  expect(formatBytes(1536)).toBe("1.5 KB");
  expect(formatBytes(5 * 1024 ** 3)).toBe("5.0 GB");
});

test("formatDuration", () => {
  expect(formatDuration("2026-01-01T00:00:00Z", "2026-01-01T00:01:05Z")).toBe("1m 5s");
  expect(formatDuration("2026-01-01T00:00:00Z", "2026-01-01T00:00:09Z")).toBe("9s");
  expect(formatDuration(null, null)).toBe("—");
});

test("relativeTime", () => {
  const now = new Date("2026-01-01T12:00:00Z").getTime();
  expect(relativeTime("2026-01-01T11:00:00Z", now)).toBe("1 hour ago");
  expect(relativeTime("2026-01-01T12:30:00Z", now)).toBe("in 30 minutes");
  expect(relativeTime(null, now)).toBe("never");
});

import { createElement, type ReactNode } from "react";
import { renderHook } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { routeEvent, useEventStream, EVENT_TYPES } from "./events";

// Payloads mirror the backend publishers:
// execution.updated   -> internal/worker/runner.go emitExec, internal/api/handlers_executions.go publishUpdated
// destination.updated -> internal/worker/upload.go emitDest
// health.changed      -> internal/app/app.go, internal/worker/runner.go healthGate
test("execution events invalidate executions, dashboard and the specific execution", () => {
  expect(routeEvent("execution.updated", { id: "e1", job_id: "j1", status: "running", stage: "dumping" })).toEqual([
    ["executions"],
    ["execution", "e1"],
    ["dashboard"],
  ]);
});
test("execution events without an id still refresh lists", () => {
  expect(routeEvent("execution.updated", {})).toEqual([["executions"], ["dashboard"]]);
});
test("destination events invalidate the execution detail", () => {
  expect(
    routeEvent("destination.updated", { execution_id: "e1", id: "d1", account_id: "a1", status: "uploading", bytes_uploaded: 0 }),
  ).toEqual([["execution", "e1"]]);
});
test("destination events without an execution id invalidate nothing", () => {
  expect(routeEvent("destination.updated", null)).toEqual([]);
});
test("health events invalidate connections and dashboard", () => {
  expect(routeEvent("health.changed", { connection_id: "c1", status: "unhealthy", message: "x" })).toEqual([
    ["connections"],
    ["dashboard"],
  ]);
});
test("unknown events invalidate nothing", () => {
  expect(routeEvent("whatever", {})).toEqual([]);
});

type Listener = (ev: MessageEvent | Event) => void;

class FakeEventSource {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 2;
  static instances: FakeEventSource[] = [];
  readyState = FakeEventSource.CONNECTING;
  closed = false;
  listeners: Record<string, Listener[]> = {};
  constructor(
    public url: string,
    public init?: EventSourceInit,
  ) {
    FakeEventSource.instances.push(this);
  }
  addEventListener(type: string, fn: Listener) {
    (this.listeners[type] ??= []).push(fn);
  }
  close() {
    this.closed = true;
    this.readyState = FakeEventSource.CLOSED;
  }
  emit(type: string, data?: string) {
    const ev = data === undefined ? new Event(type) : new MessageEvent(type, { data });
    for (const fn of this.listeners[type] ?? []) fn(ev);
  }
  open() {
    this.readyState = FakeEventSource.OPEN;
    this.emit("open");
  }
  fail(permanently: boolean) {
    this.readyState = permanently ? FakeEventSource.CLOSED : FakeEventSource.CONNECTING;
    this.emit("error");
  }
}

function setup(enabled = true) {
  const qc = new QueryClient();
  const spy = vi.spyOn(qc, "invalidateQueries").mockResolvedValue();
  const wrapper = ({ children }: { children: ReactNode }) => createElement(QueryClientProvider, { client: qc }, children);
  const hook = renderHook(({ on }) => useEventStream(on), { wrapper, initialProps: { on: enabled } });
  return { qc, spy, hook };
}

beforeEach(() => {
  FakeEventSource.instances = [];
  vi.stubGlobal("EventSource", FakeEventSource);
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

test("does not connect while disabled", () => {
  setup(false);
  expect(FakeEventSource.instances).toHaveLength(0);
});

test("connects to the events endpoint and listens to every known event type", () => {
  setup();
  expect(FakeEventSource.instances).toHaveLength(1);
  const es = FakeEventSource.instances[0];
  expect(es.url).toBe("/api/v1/events");
  for (const t of EVENT_TYPES) expect(es.listeners[t]).toHaveLength(1);
});

test("invalidates the routed query keys when an event arrives and ignores malformed data", () => {
  const { spy } = setup();
  const es = FakeEventSource.instances[0];
  es.open();
  es.emit("execution.updated", JSON.stringify({ id: "e1", job_id: "j1", status: "running", stage: "" }));
  expect(spy.mock.calls.map((c) => c[0]?.queryKey)).toEqual([["executions"], ["execution", "e1"], ["dashboard"]]);
  spy.mockClear();
  es.emit("destination.updated", "not json");
  expect(spy).not.toHaveBeenCalled();
});

test("closes the stream on unmount and when disabled", () => {
  const { hook } = setup();
  const first = FakeEventSource.instances[0];
  hook.rerender({ on: false });
  expect(first.closed).toBe(true);
  hook.rerender({ on: true });
  const second = FakeEventSource.instances[1];
  hook.unmount();
  expect(second.closed).toBe(true);
});

test("reconnects with backoff after the browser gives up, and resyncs on reconnect", () => {
  vi.useFakeTimers();
  const { spy, hook } = setup();
  const es1 = FakeEventSource.instances[0];
  es1.open();
  // Transient error: the browser retries by itself, we must not open a second connection.
  es1.fail(false);
  vi.advanceTimersByTime(60_000);
  expect(FakeEventSource.instances).toHaveLength(1);

  // Permanent failure (e.g. non-200 response): we reconnect ourselves after a delay, not immediately.
  es1.fail(true);
  expect(FakeEventSource.instances).toHaveLength(1);
  vi.advanceTimersByTime(1_000);
  expect(FakeEventSource.instances).toHaveLength(2);

  // Second consecutive failure waits longer (exponential backoff).
  const es2 = FakeEventSource.instances[1];
  es2.fail(true);
  vi.advanceTimersByTime(1_000);
  expect(FakeEventSource.instances).toHaveLength(2);
  vi.advanceTimersByTime(1_000);
  expect(FakeEventSource.instances).toHaveLength(3);

  // When the stream comes back, events may have been missed: refresh the live views once.
  spy.mockClear();
  FakeEventSource.instances[2].open();
  expect(spy.mock.calls.map((c) => c[0]?.queryKey)).toEqual([["executions"], ["execution"], ["dashboard"], ["connections"]]);

  // Unmount cancels any pending reconnect.
  FakeEventSource.instances[2].fail(true);
  hook.unmount();
  vi.advanceTimersByTime(60_000);
  expect(FakeEventSource.instances).toHaveLength(3);
});

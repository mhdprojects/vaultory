import { useEffect } from "react";
import { useQueryClient, type QueryKey } from "@tanstack/react-query";

export const EVENT_TYPES = ["execution.updated", "destination.updated", "health.changed"] as const;

const EVENTS_URL = "/api/v1/events";
const RETRY_BASE_MS = 1_000;
const RETRY_MAX_MS = 30_000;

// Everything an SSE event could have touched; refreshed once after a reconnect because events
// published while the stream was down are lost (the hub does not replay).
const RESYNC_KEYS: QueryKey[] = [["executions"], ["execution"], ["dashboard"], ["connections"]];

function str(v: unknown): string | undefined {
  return typeof v === "string" && v !== "" ? v : undefined;
}

/**
 * routeEvent maps an SSE event to the query keys to invalidate. Payloads (see api.ts *Event types):
 * execution.updated {id, job_id, status, stage}; destination.updated {execution_id, id, account_id,
 * status, bytes_uploaded}; health.changed {connection_id, status, message}.
 */
export function routeEvent(type: string, data: unknown): QueryKey[] {
  const d = (data && typeof data === "object" ? data : {}) as Record<string, unknown>;
  switch (type) {
    case "execution.updated": {
      const id = str(d.id);
      return id ? [["executions"], ["execution", id], ["dashboard"]] : [["executions"], ["dashboard"]];
    }
    case "destination.updated": {
      const id = str(d.execution_id);
      return id ? [["execution", id]] : [];
    }
    case "health.changed":
      return [["connections"], ["dashboard"]];
    default:
      return [];
  }
}

/**
 * useEventStream keeps one EventSource open while enabled and invalidates the affected queries per event.
 * EventSource sends the session cookie (same origin) and needs no CSRF header (GET). Transient drops are
 * retried by the browser; when it gives up (readyState CLOSED, e.g. non-200 response) we reconnect
 * ourselves with exponential backoff so a restart of the server does not leave the UI stale or cause a
 * reconnect storm.
 */
export function useEventStream(enabled: boolean) {
  const qc = useQueryClient();
  useEffect(() => {
    if (!enabled || typeof EventSource === "undefined") return;
    let es: EventSource | null = null;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let failures = 0;
    let hadConnection = false;
    let disposed = false;

    const invalidate = (keys: QueryKey[]) => {
      for (const queryKey of keys) void qc.invalidateQueries({ queryKey });
    };

    const connect = () => {
      const src = new EventSource(EVENTS_URL);
      es = src;
      src.addEventListener("open", () => {
        failures = 0;
        if (hadConnection) invalidate(RESYNC_KEYS);
        hadConnection = true;
      });
      src.addEventListener("error", () => {
        if (disposed || src.readyState !== EventSource.CLOSED) return; // browser is retrying by itself
        src.close();
        const delay = Math.min(RETRY_MAX_MS, RETRY_BASE_MS * 2 ** failures);
        failures++;
        timer = setTimeout(connect, delay);
      });
      for (const type of EVENT_TYPES) {
        src.addEventListener(type, (ev) => {
          let data: unknown;
          try {
            data = JSON.parse((ev as MessageEvent<string>).data);
          } catch {
            return; // malformed frame: nothing reliable to act on
          }
          invalidate(routeEvent(type, data));
        });
      }
    };

    connect();
    return () => {
      disposed = true;
      clearTimeout(timer);
      es?.close();
    };
  }, [enabled, qc]);
}

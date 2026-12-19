import { useState } from "react";
import { Link, useParams } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ApiError, api, errorMessage, qs, type CancelResult, type ExecStatus, type ExecutionDetail, type LogEntry } from "@/lib/api";
import { formatBytes, formatDuration, relativeTime } from "@/lib/format";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { StatusBadge } from "@/components/StatusBadge";

/** Fallback polling while the execution is active, in case the SSE stream is down. */
const POLL_MS = 3000;
/** Backend default page size of GET /executions/{id}/logs when no limit is given (max 1000). */
const LOG_PAGE = 500;
const MAX_LOG_ENTRIES = 20_000;
const ACTIVE: ExecStatus[] = ["queued", "running"];
/** Statuses that can go back to queued (domain.CanTransition) — retry-upload also needs a staged artifact. */
const RETRYABLE: ExecStatus[] = ["partial", "failed", "interrupted"];

/**
 * Logs are append-only and ordered by id, so a refetch only asks for entries after the last one already loaded
 * (?after=<id>) and appends them, instead of downloading the whole log on every SSE event or poll.
 */
async function fetchLogs(id: string, prev: LogEntry[] | undefined): Promise<LogEntry[]> {
  let out = prev ?? [];
  for (let i = 0; i < MAX_LOG_ENTRIES / LOG_PAGE; i++) {
    const after = out.length ? out[out.length - 1].id : 0;
    const page = await api.get<LogEntry[]>(`/executions/${id}/logs${qs({ after: after || undefined })}`);
    if (!Array.isArray(page) || page.length === 0) break;
    out = out.concat(page);
    if (page.length < LOG_PAGE || out.length >= MAX_LOG_ENTRIES) break;
  }
  return out;
}

const levelClass = (level: string) =>
  level === "error" ? "text-red-400" : level === "warn" || level === "warning" ? "text-amber-300" : level === "debug" ? "text-slate-400" : "";

function cancelNote(r: CancelResult | undefined): string {
  if (r?.status === "cancelled") return "Execution cancelled.";
  const now = r?.status ? ` Current status: ${r.status}.` : "";
  return `Cancellation requested.${now} A running execution stops at the next safe point and may still finish with another status.`;
}

export default function ExecutionDetailPage() {
  const { id = "" } = useParams();
  const qc = useQueryClient();
  const [confirmCancel, setConfirmCancel] = useState(false);
  const logsKey = ["execution", id, "logs"];

  // Keys match lib/events.ts: SSE execution.updated / destination.updated invalidate ["execution", id] (and, by
  // prefix, the logs below); polling only runs while the execution is still active.
  const detail = useQuery({
    queryKey: ["execution", id],
    queryFn: () => api.get<ExecutionDetail>(`/executions/${id}`),
    refetchInterval: (q) => (q.state.data && ACTIVE.includes(q.state.data.status) ? POLL_MS : false),
  });
  const active = !!detail.data && ACTIVE.includes(detail.data.status);
  const logs = useQuery({
    queryKey: logsKey,
    queryFn: () => fetchLogs(id, qc.getQueryData<LogEntry[]>(logsKey)),
    enabled: !!detail.data,
    refetchInterval: active ? POLL_MS : false,
  });

  const refresh = () => {
    void qc.invalidateQueries({ queryKey: ["execution", id] });
    void qc.invalidateQueries({ queryKey: ["executions"] });
    void qc.invalidateQueries({ queryKey: ["dashboard"] });
    void qc.invalidateQueries({ queryKey: ["jobs"] });
  };
  const cancel = useMutation({
    mutationFn: () => api.post<CancelResult>(`/executions/${id}/cancel`),
    onSettled: () => {
      setConfirmCancel(false);
      refresh();
    },
  });
  const retry = useMutation({ mutationFn: () => api.post(`/executions/${id}/retry-upload`), onSettled: refresh });

  if (detail.isError) {
    const gone = detail.error instanceof ApiError && detail.error.status === 404;
    return (
      <div className="space-y-3">
        <p role="alert" className="text-sm text-red-600">
          {gone ? "Execution not found: it may have been deleted with its job." : `Could not load the execution: ${errorMessage(detail.error)}`}
        </p>
        <Link to="/executions" className="text-sm underline">
          Back to executions
        </Link>
      </div>
    );
  }
  const d = detail.data;
  if (!d) {
    return (
      <div role="status" className="text-sm text-slate-500">
        Loading…
      </div>
    );
  }
  const retryable = RETRYABLE.includes(d.status) && !!d.artifact?.staged;
  const actionError = cancel.error ?? retry.error;

  return (
    <div className="space-y-6">
      <Link to="/executions" className="text-sm text-slate-500 hover:underline">
        ← Executions
      </Link>
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div>
          <h1 className="text-xl font-semibold">
            <Link to={`/jobs/${d.job_id}`} className="hover:underline">
              {d.job_name || d.job_id}
            </Link>
          </h1>
          <div className="mt-1 flex flex-wrap items-center gap-2 text-sm text-slate-600">
            <StatusBadge status={d.status} />
            {d.stage && <span>stage: {d.stage}</span>}
            <span>{d.trigger_type}</span>
            {d.attempt > 1 && <span>attempt {d.attempt}</span>}
            <span title={d.started_at ?? undefined}>started {d.started_at ? relativeTime(d.started_at) : "not yet"}</span>
            <span>duration {formatDuration(d.started_at, d.finished_at)}</span>
          </div>
          {(d.files_count > 0 || d.bytes_processed > 0) && (
            <p className="mt-1 text-sm text-slate-600">
              Processed {d.files_count > 0 && `${d.files_count} files, `}
              {formatBytes(d.bytes_processed)}
            </p>
          )}
          {d.error_message && <p className="mt-2 text-sm text-red-600">{d.error_message}</p>}
        </div>
        <div className="flex gap-2">
          {active && (
            <Button type="button" variant="outline" disabled={cancel.isPending} onClick={() => setConfirmCancel(true)}>
              {cancel.isPending ? "Cancelling…" : "Cancel execution…"}
            </Button>
          )}
          {retryable && (
            <Button type="button" disabled={retry.isPending} onClick={() => !retry.isPending && retry.mutate()}>
              {retry.isPending ? "Retrying…" : "Retry upload"}
            </Button>
          )}
        </div>
      </div>
      {cancel.isSuccess && (
        <p role="status" className="text-sm text-slate-700">
          {cancelNote(cancel.data)}
        </p>
      )}
      {actionError && (
        <p role="alert" className="text-sm text-red-600">
          {errorMessage(actionError)}
        </p>
      )}

      {d.artifact && (
        <section aria-labelledby="artifact-title" className="rounded-lg border bg-white p-4 text-sm">
          <h2 id="artifact-title" className="sr-only">
            Artifact
          </h2>
          <div className="font-medium break-all">{d.artifact.file_name}</div>
          <div className="text-slate-500">{formatBytes(d.artifact.size_bytes)}</div>
          <div className="font-mono text-xs break-all text-slate-500">sha256 {d.artifact.sha256}</div>
          <div className="mt-1 text-xs text-slate-500">
            {d.artifact.staged
              ? "A local copy is kept until every destination has it, so failed uploads can be retried."
              : RETRYABLE.includes(d.status)
                ? "The local copy has been removed; run the job again to retry."
                : "The local copy has been removed."}
          </div>
        </section>
      )}

      <section aria-labelledby="dest-title" className="rounded-lg border bg-white">
        <h2 id="dest-title" className="border-b p-3 text-sm font-medium">
          Destinations
        </h2>
        {d.destinations.length === 0 && <p className="p-3 text-sm text-slate-500">No uploads yet.</p>}
        <ul>
          {d.destinations.map((x) => {
            const size = d.artifact?.size_bytes ?? 0;
            const pct = size > 0 ? Math.min(100, Math.round((x.bytes_uploaded / size) * 100)) : 0;
            return (
              <li key={x.id} className="flex flex-wrap items-center justify-between gap-4 border-b p-3 last:border-0">
                <div className="min-w-0">
                  <div className="font-medium">
                    {x.account_name} <span className="text-xs text-slate-500">{x.provider}</span>
                  </div>
                  {x.object_key && <div className="font-mono text-xs break-all text-slate-500">{x.object_key}</div>}
                  {x.error_message && <div className="text-sm text-red-600">{x.error_message}</div>}
                  {x.next_retry_at && <div className="text-xs text-slate-500">next retry {relativeTime(x.next_retry_at)}</div>}
                  {x.deleted_at && <div className="text-xs text-slate-500">removed by retention {relativeTime(x.deleted_at)}</div>}
                </div>
                <div className="flex items-center gap-3 text-sm">
                  {x.status === "uploading" && size > 0 && (
                    <div className="flex items-center gap-2">
                      <div
                        role="progressbar"
                        aria-label={`Upload progress for ${x.account_name}`}
                        aria-valuemin={0}
                        aria-valuemax={100}
                        aria-valuenow={pct}
                        className="h-2 w-32 overflow-hidden rounded bg-slate-200"
                      >
                        <div className="h-full bg-blue-500" style={{ width: `${pct}%` }} />
                      </div>
                      <span>{`${formatBytes(x.bytes_uploaded)} / ${formatBytes(size)}`}</span>
                    </div>
                  )}
                  <span className="text-slate-500">attempts {x.attempts}</span>
                  <StatusBadge status={x.status} />
                </div>
              </li>
            );
          })}
        </ul>
      </section>

      <section aria-labelledby="logs-title" className="space-y-2">
        <h2 id="logs-title" className="text-sm font-medium">
          Log
        </h2>
        {logs.isError && (
          <p role="alert" className="text-sm text-red-600">
            Could not load the log: {errorMessage(logs.error)}
          </p>
        )}
        {/* Messages are rendered as React text (escaped), never as HTML. */}
        <div role="log" aria-live="polite" className="max-h-[32rem] overflow-auto rounded-lg border bg-slate-950 p-3 font-mono text-xs text-slate-100">
          {(logs.data ?? []).length === 0 && <div className="text-slate-400">{logs.isPending ? "Loading…" : "No log entries yet."}</div>}
          {(logs.data ?? []).map((l) => (
            <div key={l.id} className={`whitespace-pre-wrap break-words ${levelClass(l.level)}`}>
              {`${new Date(l.ts).toLocaleTimeString()} ${l.level.toUpperCase()} [${l.stage || "-"}] ${l.message}`}
            </div>
          ))}
        </div>
      </section>

      {confirmCancel && (
        <Dialog open onOpenChange={(open) => !open && !cancel.isPending && setConfirmCancel(false)}>
          <DialogContent>
            <DialogHeader>
              <DialogTitle>Cancel execution</DialogTitle>
              <DialogDescription>
                Stop this {d.status} execution of <b>{d.job_name || d.job_id}</b>? Work in progress is discarded; if an upload is almost done the
                execution may still finish.
              </DialogDescription>
            </DialogHeader>
            <DialogFooter>
              <Button type="button" variant="outline" disabled={cancel.isPending} onClick={() => setConfirmCancel(false)}>
                Keep running
              </Button>
              <Button type="button" variant="destructive" disabled={cancel.isPending} onClick={() => !cancel.isPending && cancel.mutate()}>
                {cancel.isPending ? "Cancelling…" : "Cancel execution"}
              </Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>
      )}
    </div>
  );
}

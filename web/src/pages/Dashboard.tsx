import { useQuery } from "@tanstack/react-query";
import { type Dashboard as Dash, api } from "@/lib/api";
import { formatBytes, relativeTime } from "@/lib/format";

function Stat({ id, label, value }: { id: string; label: string; value: number }) {
  return (
    <div className="rounded-lg border bg-white p-4">
      <div className="text-xs uppercase text-slate-500">{label}</div>
      <div data-testid={`stat-${id}`} className="text-2xl font-semibold">
        {value}
      </div>
    </div>
  );
}

export default function Dashboard() {
  // Key ["dashboard"] is invalidated by SSE events (src/lib/events.ts).
  const q = useQuery({ queryKey: ["dashboard"], queryFn: () => api.get<Dash>("/dashboard") });
  if (q.isError && !q.data) {
    return (
      <p role="alert" className="text-sm text-red-600">
        Could not load the dashboard: {(q.error as Error).message}
      </p>
    );
  }
  if (!q.data) {
    return (
      <div role="status" className="text-sm text-slate-500">
        Loading…
      </div>
    );
  }
  const d = q.data;
  return (
    <div className="space-y-6">
      <h1 className="text-xl font-semibold">Dashboard</h1>
      <div className="grid grid-cols-2 gap-4 md:grid-cols-5">
        <Stat id="running" label="Running" value={d.running} />
        <Stat id="queued" label="Queued" value={d.queued} />
        <Stat id="succeeded" label="Succeeded" value={d.succeeded} />
        <Stat id="partial" label="Partial" value={d.partial} />
        <Stat id="failed" label="Failed" value={d.failed} />
      </div>
      <div className="grid gap-4 md:grid-cols-3">
        <div className="rounded-lg border bg-white p-4">
          <div className="text-xs uppercase text-slate-500">Last backup</div>
          <div title={d.last_backup_at ?? undefined}>{relativeTime(d.last_backup_at)}</div>
        </div>
        <div className="rounded-lg border bg-white p-4">
          <div className="text-xs uppercase text-slate-500">Next run</div>
          {d.next_run ? (
            <div>
              <div>{d.next_run.job_name}</div>
              <div className="text-sm text-slate-500" title={d.next_run.at}>
                {relativeTime(d.next_run.at)}
              </div>
            </div>
          ) : (
            <div>No schedule</div>
          )}
        </div>
        <div className="rounded-lg border bg-white p-4">
          <div className="text-xs uppercase text-slate-500">Stored</div>
          <div>{formatBytes(d.tracked_bytes)}</div>
        </div>
      </div>
      <div className="rounded-lg border bg-white p-4">
        <div className="mb-2 text-xs uppercase text-slate-500">Database health</div>
        <div className="flex flex-wrap gap-6 text-sm">
          <span>
            Healthy <b data-testid="health-healthy">{d.health.healthy}</b>
          </span>
          <span>
            Degraded <b data-testid="health-degraded">{d.health.degraded}</b>
          </span>
          <span>
            Unhealthy <b data-testid="health-unhealthy">{d.health.unhealthy}</b>
          </span>
          <span>
            Unknown <b data-testid="health-unknown">{d.health.unknown}</b>
          </span>
        </div>
      </div>
    </div>
  );
}

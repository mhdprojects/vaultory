import { Link, useSearchParams } from "react-router-dom";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { api, errorMessage, qs, type ExecStatus, type Execution, type Job } from "@/lib/api";
import { formatDuration } from "@/lib/format";
import { StatusBadge } from "@/components/StatusBadge";
import { Button } from "@/components/ui/button";

/** Page size sent as ?limit= (backend default 50, max 200). A full page means there may be more. */
export const PAGE_SIZE = 50;
const STATUSES: ExecStatus[] = ["queued", "running", "succeeded", "partial", "failed", "cancelled", "interrupted"];

const selectClass =
  "h-8 rounded-lg border border-input bg-transparent px-2.5 text-sm outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50";

export default function Executions() {
  const [params, setParams] = useSearchParams();
  const jobId = params.get("job_id") ?? "";
  const status = params.get("status") ?? "";
  const jobs = useQuery({ queryKey: ["jobs"], queryFn: () => api.get<Job[]>("/jobs") });

  // Key starts with "executions" so SSE execution.updated (and the reconnect resync) refreshes every page.
  const q = useInfiniteQuery({
    queryKey: ["executions", { job_id: jobId, status }],
    queryFn: ({ pageParam }) => api.get<Execution[]>(`/executions${qs({ job_id: jobId, status, limit: PAGE_SIZE, before: pageParam })}`),
    initialPageParam: undefined as string | undefined,
    // Keyset pagination: the next page is everything queued before the last row of this one.
    getNextPageParam: (last) => (Array.isArray(last) && last.length >= PAGE_SIZE ? last[last.length - 1].id : undefined),
  });

  function setFilter(key: "job_id" | "status", value: string) {
    const next = new URLSearchParams(params);
    if (value) next.set(key, value);
    else next.delete(key);
    setParams(next, { replace: true });
  }

  const rows = q.data?.pages.flatMap((p) => (Array.isArray(p) ? p : [])) ?? [];

  return (
    <div className="space-y-4">
      <h1 className="text-xl font-semibold">Executions</h1>
      <div className="flex flex-wrap items-end gap-4">
        <div className="space-y-1">
          <label htmlFor="exec-filter-job" className="block text-sm font-medium">
            Job
          </label>
          <select id="exec-filter-job" className={selectClass} value={jobId} onChange={(e) => setFilter("job_id", e.target.value)}>
            <option value="">All jobs</option>
            {(jobs.data ?? []).map((j) => (
              <option key={j.id} value={j.id}>
                {j.name}
              </option>
            ))}
            {jobId && jobs.data && !jobs.data.some((j) => j.id === jobId) && <option value={jobId}>Unknown job</option>}
          </select>
        </div>
        <div className="space-y-1">
          <label htmlFor="exec-filter-status" className="block text-sm font-medium">
            Status
          </label>
          <select id="exec-filter-status" className={selectClass} value={status} onChange={(e) => setFilter("status", e.target.value)}>
            <option value="">All statuses</option>
            {STATUSES.map((s) => (
              <option key={s} value={s}>
                {s.charAt(0).toUpperCase() + s.slice(1)}
              </option>
            ))}
          </select>
        </div>
      </div>

      {q.isPending && (
        <div role="status" className="text-sm text-slate-500">
          Loading…
        </div>
      )}
      {q.isError && !q.isFetchNextPageError && (
        <p role="alert" className="text-sm text-red-600">
          Could not load executions: {errorMessage(q.error)}
        </p>
      )}
      {q.data && rows.length === 0 && <div className="rounded-lg border bg-white p-6 text-sm text-slate-500">No executions found.</div>}
      {rows.length > 0 && (
        <div className="overflow-x-auto rounded-lg border bg-white">
          <table className="w-full text-left text-sm">
            <caption className="sr-only">Backup executions, newest first</caption>
            <thead className="bg-slate-50 text-xs text-slate-500">
              <tr>
                <th scope="col" className="p-3">Job</th>
                <th scope="col" className="p-3">Trigger</th>
                <th scope="col" className="p-3">Status</th>
                <th scope="col" className="p-3">Started</th>
                <th scope="col" className="p-3">Duration</th>
                <th scope="col" className="p-3">Error</th>
                <th scope="col" className="p-3">Download</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((e) => (
                <tr key={e.id} className="border-t hover:bg-slate-50">
                  <td className="p-3">
                    <Link to={`/executions/${e.id}`} className="font-medium hover:underline">
                      {e.job_name || e.job_id}
                    </Link>
                  </td>
                  <td className="p-3">
                    {e.trigger_type}
                    {e.attempt > 1 && <span className="text-xs text-slate-500"> · attempt {e.attempt}</span>}
                  </td>
                  <td className="p-3">
                    <StatusBadge status={e.status} />
                    {e.stage && <span className="ml-1 text-xs text-slate-500">{e.stage}</span>}
                  </td>
                  <td className="p-3 whitespace-nowrap">{new Date(e.started_at ?? e.queued_at).toLocaleString()}</td>
                  <td className="p-3 whitespace-nowrap">{formatDuration(e.started_at, e.finished_at)}</td>
                  <td className="max-w-xs truncate p-3 text-red-600" title={e.error_message || undefined}>
                    {e.error_message}
                  </td>
                  <td className="p-3 whitespace-nowrap">
                    {e.download_dest_id && (
                      <a
                        href={`/api/v1/executions/${e.id}/destinations/${e.download_dest_id}/download`}
                        download
                        className="text-blue-600 hover:underline"
                      >
                        Download
                      </a>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {q.isFetchNextPageError && (
        <p role="alert" className="text-sm text-red-600">
          Could not load more: {errorMessage(q.error)}
        </p>
      )}
      {q.hasNextPage && (
        <Button type="button" variant="outline" disabled={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()}>
          {q.isFetchingNextPage ? "Loading…" : "Load more"}
        </Button>
      )}
    </div>
  );
}

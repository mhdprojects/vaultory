import { useMemo, useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, errorMessage, jobToInput, type Execution, type Job, type StorageAccount } from "@/lib/api";
import { describeCron } from "@/lib/cron";
import { PROVIDERS } from "@/lib/providers";
import { Badge } from "@/components/ui/badge";
import { Button, buttonVariants } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";

const QUERY_KEY = ["jobs"];

function useInvalidateAfterChange() {
  const qc = useQueryClient();
  return () => {
    void qc.invalidateQueries({ queryKey: ["jobs"] });
    void qc.invalidateQueries({ queryKey: ["executions"] });
    void qc.invalidateQueries({ queryKey: ["dashboard"] });
  };
}

/** Daftar tujuan upload: nama akun, tipe provider, dan folder remote-nya. */
function Destinations({ job, accounts }: { job: Job; accounts: Map<string, StorageAccount> | undefined }) {
  if (job.destinations.length === 0) return <span className="text-xs text-slate-400">None</span>;
  return (
    <ul className="space-y-1.5">
      {job.destinations.map((d) => {
        const acc = accounts?.get(d.account_id);
        return (
          <li key={d.account_id} className="leading-tight">
            <div className="flex items-center gap-1.5">
              <span className="font-medium">{acc ? acc.name : accounts ? "Unknown account" : "…"}</span>
              {acc && (
                <Badge variant="outline" className="h-4 px-1.5 text-[10px]">
                  {PROVIDERS[acc.provider]?.label ?? acc.provider}
                </Badge>
              )}
            </div>
            <div className="font-mono text-xs text-slate-500">{d.remote_dir ? `/${d.remote_dir.replace(/^\/+/, "")}` : "/ (root)"}</div>
          </li>
        );
      })}
    </ul>
  );
}

function JobRow({ job, accounts, onDelete }: { job: Job; accounts: Map<string, StorageAccount> | undefined; onDelete: () => void }) {
  const navigate = useNavigate();
  const invalidate = useInvalidateAfterChange();
  // One mutation per row so a pending action only disables its own controls.
  const run = useMutation({
    mutationFn: () => api.post<Execution>(`/jobs/${job.id}/run`),
    onSuccess: (e) => {
      invalidate();
      if (e?.id) navigate(`/executions/${e.id}`);
    },
  });
  const toggle = useMutation({
    // PUT replaces the whole job, so send every field with only "enabled" changed.
    mutationFn: (enabled: boolean) => api.put<Job>(`/jobs/${job.id}`, jobToInput(job, { enabled })),
    onSettled: invalidate,
  });
  const err = run.error ?? toggle.error;

  return (
    <tr className="border-t align-top">
      <td className="p-3">
        <Link to={`/jobs/${job.id}`} className="font-medium hover:underline">
          {job.name}
        </Link>
        {job.description && <div className="max-w-xs truncate text-xs text-slate-500">{job.description}</div>}
        {err && (
          <p role="alert" className="mt-1 text-sm text-red-600">
            {errorMessage(err)}
          </p>
        )}
      </td>
      <td className="p-3">
        <Badge variant="outline" className="border-0 bg-slate-100 font-medium text-slate-700">
          {job.job_type === "database" ? "Database" : "Files"}
        </Badge>
      </td>
      <td className="p-3">
        <div>{describeCron(job.schedule_cron)}</div>
        {job.schedule_cron && <div className="text-xs text-slate-500">{job.timezone}</div>}
      </td>
      <td className="p-3">
        <Destinations job={job} accounts={accounts} />
      </td>
      <td className="p-3">
        {/* Badge sekaligus tombol toggle: klik untuk mengaktifkan/menonaktifkan jadwal. */}
        <button
          type="button"
          aria-label={`Enabled ${job.name}`}
          aria-pressed={job.enabled}
          title={job.enabled ? "Scheduled runs are on. Click to disable." : "Scheduled runs are off. Click to enable."}
          disabled={toggle.isPending}
          onClick={() => toggle.mutate(!job.enabled)}
          className="rounded-4xl disabled:opacity-60"
        >
          <Badge variant="outline" className={`border-0 font-medium ${job.enabled ? "bg-green-100 text-green-800" : "bg-slate-100 text-slate-600"}`}>
            <span aria-hidden className={`size-1.5 rounded-full ${job.enabled ? "bg-green-600" : "bg-slate-400"}`} />
            {job.enabled ? "Enabled" : "Disabled"}
          </Badge>
        </button>
      </td>
      <td className="p-3">
        <div className="flex justify-end gap-2 whitespace-nowrap">
          <Button type="button" size="sm" disabled={run.isPending} onClick={() => run.mutate()} aria-label={`Run ${job.name} now`}>
            {run.isPending ? "Starting…" : "Run now"}
          </Button>
          <Link to={`/executions?job_id=${encodeURIComponent(job.id)}`} className={buttonVariants({ variant: "outline", size: "sm" })} aria-label={`History of ${job.name}`}>
            History
          </Link>
          <Link to={`/jobs/${job.id}`} className={buttonVariants({ variant: "outline", size: "sm" })} aria-label={`Edit ${job.name}`}>
            Edit
          </Link>
          <Button type="button" variant="outline" size="sm" onClick={onDelete} aria-label={`Delete ${job.name}`}>
            Delete
          </Button>
        </div>
      </td>
    </tr>
  );
}

function DeleteDialog({ job, onClose }: { job: Job; onClose: () => void }) {
  const invalidate = useInvalidateAfterChange();
  const remove = useMutation({
    mutationFn: () => api.del(`/jobs/${job.id}`),
    onSuccess: () => {
      invalidate();
      onClose();
    },
  });
  return (
    <Dialog open onOpenChange={(open) => !open && !remove.isPending && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Delete job</DialogTitle>
          <DialogDescription>
            Delete <b>{job.name}</b> and its execution history? Backups already uploaded stay in storage. This cannot be undone.
          </DialogDescription>
        </DialogHeader>
        {remove.error && (
          <p role="alert" className="text-sm text-red-600">
            {errorMessage(remove.error)}
          </p>
        )}
        <DialogFooter>
          <Button type="button" variant="outline" onClick={onClose} disabled={remove.isPending}>
            Cancel
          </Button>
          <Button type="button" variant="destructive" onClick={() => !remove.isPending && remove.mutate()} disabled={remove.isPending}>
            {remove.isPending ? "Deleting…" : "Delete"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

export default function Jobs() {
  const [deleting, setDeleting] = useState<Job | null>(null);
  const q = useQuery({ queryKey: QUERY_KEY, queryFn: () => api.get<Job[]>("/jobs") });
  const accs = useQuery({ queryKey: ["storage-accounts"], queryFn: () => api.get<StorageAccount[]>("/storage-accounts") });
  const accounts = useMemo(() => (accs.data ? new Map(accs.data.map((a) => [a.id, a])) : undefined), [accs.data]);

  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between">
        <h1 className="text-xl font-semibold">Jobs</h1>
        <Link to="/jobs/new" className={buttonVariants()}>
          New job
        </Link>
      </div>
      {q.isPending && (
        <div role="status" className="text-sm text-slate-500">
          Loading…
        </div>
      )}
      {q.isError && (
        <p role="alert" className="text-sm text-red-600">
          Could not load jobs: {errorMessage(q.error)}
        </p>
      )}
      {q.data && q.data.length === 0 && (
        <div className="rounded-lg border bg-white p-6 text-sm text-slate-500">
          No jobs yet.{" "}
          <Link to="/jobs/new" className="underline">
            Create your first backup job
          </Link>
          .
        </div>
      )}
      {q.data && q.data.length > 0 && (
        <div className="overflow-x-auto rounded-lg border bg-white">
          <table className="w-full text-left text-sm">
            <caption className="sr-only">Backup jobs</caption>
            <thead className="bg-slate-50 text-xs text-slate-500">
              <tr>
                <th scope="col" className="p-3">Name</th>
                <th scope="col" className="p-3">Type</th>
                <th scope="col" className="p-3">Schedule</th>
                <th scope="col" className="p-3">Destinations</th>
                <th scope="col" className="p-3">Status</th>
                <th scope="col" className="p-3 text-right">
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {q.data.map((j) => (
                <JobRow key={j.id} job={j} accounts={accounts} onDelete={() => setDeleting(j)} />
              ))}
            </tbody>
          </table>
        </div>
      )}
      {deleting && <DeleteDialog job={deleting} onClose={() => setDeleting(null)} />}
    </div>
  );
}

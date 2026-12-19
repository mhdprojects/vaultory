import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ApiError, type Connection, type HealthResult, api } from "@/lib/api";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { StatusBadge } from "@/components/StatusBadge";
import { ConnectionForm } from "@/components/ConnectionForm";
import { relativeTime } from "@/lib/format";

/** Job names from a 409 in_use error (internal/api/errors.go: details.jobs). */
function inUseJobs(err: unknown): string[] | null {
  if (!(err instanceof ApiError) || err.code !== "in_use") return null;
  const jobs = (err.details as { jobs?: unknown } | undefined)?.jobs;
  return Array.isArray(jobs) ? jobs.filter((j): j is string => typeof j === "string") : [];
}

function ConnectionRow({
  c,
  onEdit,
  onDelete,
}: {
  c: Connection;
  onEdit: () => void;
  onDelete: () => void;
}) {
  const qc = useQueryClient();
  // One mutation per row so a running check only disables its own button.
  const check = useMutation({
    mutationFn: () => api.post<HealthResult>(`/connections/${c.id}/health-check`),
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: ["connections"] });
      void qc.invalidateQueries({ queryKey: ["dashboard"] });
    },
  });
  return (
    <li className="flex flex-wrap items-center justify-between gap-4 p-4">
      <div className="min-w-0">
        <div className="font-medium">
          {c.name} <span className="text-xs text-slate-500">{c.db_type}</span>
          {!c.health_enabled && <span className="ml-2 text-xs text-slate-500">(monitoring off)</span>}
        </div>
        <div className="text-sm text-slate-500">
          {c.username}@{c.host}:{c.port}/{c.database_name}
        </div>
        {c.password_unreadable && (
          <div className="mt-1 text-sm text-amber-700">Stored password cannot be decrypted; edit to re-enter it.</div>
        )}
        {c.health ? (
          <div className="mt-1 flex flex-wrap items-center gap-2 text-sm">
            <StatusBadge status={c.health.status} />
            <span>{c.health.message}</span>
            <span className="text-slate-400" title={c.health.checked_at}>
              {c.health.latency_ms} ms · {relativeTime(c.health.checked_at)}
            </span>
          </div>
        ) : (
          <div className="mt-1 text-sm text-slate-500">Not checked yet</div>
        )}
        {check.error && (
          <p role="alert" className="mt-1 text-sm text-red-600">
            Health check failed: {(check.error as Error).message}
          </p>
        )}
      </div>
      <div className="flex gap-2">
        <Button type="button" variant="outline" size="sm" disabled={check.isPending} onClick={() => check.mutate()}>
          {check.isPending ? "Checking…" : "Check now"}
        </Button>
        <Button type="button" variant="outline" size="sm" onClick={onEdit} aria-label={`Edit ${c.name}`}>
          Edit
        </Button>
        <Button type="button" variant="outline" size="sm" onClick={onDelete} aria-label={`Delete ${c.name}`}>
          Delete
        </Button>
      </div>
    </li>
  );
}

function DeleteDialog({ connection, onClose }: { connection: Connection; onClose: () => void }) {
  const qc = useQueryClient();
  const remove = useMutation({
    mutationFn: () => api.del(`/connections/${connection.id}`),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["connections"] });
      void qc.invalidateQueries({ queryKey: ["dashboard"] });
      onClose();
    },
  });
  const jobs = inUseJobs(remove.error);
  return (
    <Dialog open onOpenChange={(open) => !open && !remove.isPending && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Delete database connection</DialogTitle>
          <DialogDescription>
            Delete <b>{connection.name}</b>? Its health history is removed too. This cannot be undone.
          </DialogDescription>
        </DialogHeader>
        {remove.error && (
          <div role="alert" className="text-sm text-red-600">
            {jobs && jobs.length > 0 ? (
              <>
                <p>This connection is used by these jobs. Remove or change them first:</p>
                <ul className="mt-1 list-disc pl-5">
                  {jobs.map((j) => (
                    <li key={j}>{j}</li>
                  ))}
                </ul>
              </>
            ) : (
              <p>{(remove.error as Error).message}</p>
            )}
          </div>
        )}
        <DialogFooter>
          <Button type="button" variant="outline" onClick={onClose} disabled={remove.isPending}>
            Cancel
          </Button>
          <Button type="button" variant="destructive" onClick={() => remove.mutate()} disabled={remove.isPending}>
            {remove.isPending ? "Deleting…" : "Delete"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

export default function Connections() {
  const [editing, setEditing] = useState<Connection | "new" | null>(null);
  const [deleting, setDeleting] = useState<Connection | null>(null);
  // Key ["connections"] is invalidated by SSE health events (src/lib/events.ts).
  const q = useQuery({ queryKey: ["connections"], queryFn: () => api.get<Connection[]>("/connections") });

  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between">
        <h1 className="text-xl font-semibold">Databases</h1>
        <Button type="button" onClick={() => setEditing("new")}>
          Add database
        </Button>
      </div>
      {q.isPending && (
        <div role="status" className="text-sm text-slate-500">
          Loading…
        </div>
      )}
      {q.isError && (
        <p role="alert" className="text-sm text-red-600">
          Could not load connections: {(q.error as Error).message}
        </p>
      )}
      {q.data && (
        <ul className="divide-y rounded-lg border bg-white">
          {q.data.map((c) => (
            <ConnectionRow key={c.id} c={c} onEdit={() => setEditing(c)} onDelete={() => setDeleting(c)} />
          ))}
          {q.data.length === 0 && <li className="p-6 text-sm text-slate-500">No databases yet.</li>}
        </ul>
      )}
      {editing && (
        <ConnectionForm
          key={editing === "new" ? "new" : editing.id}
          connection={editing === "new" ? null : editing}
          onClose={() => setEditing(null)}
        />
      )}
      {deleting && <DeleteDialog connection={deleting} onClose={() => setDeleting(null)} />}
    </div>
  );
}

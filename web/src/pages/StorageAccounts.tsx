import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, inUseJobs, type StorageAccount, type StorageTestResult } from "@/lib/api";
import { PROVIDERS, describeAccount } from "@/lib/providers";
import { relativeTime } from "@/lib/format";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { StorageAccountForm } from "@/components/StorageAccountForm";

const QUERY_KEY = ["storage-accounts"];

interface OAuthNotice {
  ok: boolean;
  message: string;
}

/**
 * The Google Drive OAuth callback (internal/api/handlers_accounts.go gdriveCallback) redirects to
 * "/?gdrive=ok#/storage-accounts" or "/?gdrive=error&message=...#/storage-accounts". The query string sits
 * before the hash, so it is read from window.location, not from the hash router.
 */
// The fixed messages gdriveCallback/callbackMessage can emit. Anything else in the URL is attacker-controllable
// text (anyone can craft a link to this page) and is never displayed.
const CALLBACK_MESSAGES = new Set([
  "authorization was denied or failed",
  "invalid or expired authorization state",
  "storage account no longer exists",
  "stored credentials cannot be decrypted; re-enter them",
  "invalid authorization request",
  "google token exchange failed",
  "authorization failed",
]);

function readOAuthNotice(): OAuthNotice | null {
  const sp = new URLSearchParams(window.location.search);
  const v = sp.get("gdrive");
  if (v === "ok") return { ok: true, message: "Google Drive authorized." };
  if (v === "error") {
    const m = sp.get("message") ?? "";
    return { ok: false, message: CALLBACK_MESSAGES.has(m) ? `Google Drive authorization failed: ${m}` : "Google Drive authorization failed." };
  }
  return null;
}

/** Only ever navigate to Google's consent page, whatever the API returned. */
function isGoogleAuthURL(raw: string): boolean {
  try {
    const u = new URL(raw);
    return u.protocol === "https:" && u.hostname === "accounts.google.com" && !u.username && !u.password && (u.port === "" || u.port === "443");
  } catch {
    return false;
  }
}

function clearOAuthParams() {
  const sp = new URLSearchParams(window.location.search);
  if (!sp.has("gdrive")) return;
  sp.delete("gdrive");
  sp.delete("message");
  const q = sp.toString();
  // Keep the router's history state and the hash route; only drop the one-shot query parameters.
  window.history.replaceState(window.history.state, "", `${window.location.pathname}${q ? `?${q}` : ""}${window.location.hash}`);
}

function AccountRow({ a, onEdit, onDelete }: { a: StorageAccount; onEdit: () => void; onDelete: () => void }) {
  const qc = useQueryClient();
  // One mutation per row so a running action only disables its own buttons.
  const test = useMutation({
    mutationFn: () => api.post<StorageTestResult>(`/storage-accounts/${a.id}/test`),
    // The backend records the result on the account (last_test_*), so refetch instead of keeping it locally.
    onSettled: () => void qc.invalidateQueries({ queryKey: QUERY_KEY }),
  });
  const authorize = useMutation({
    mutationFn: async () => {
      const r = await api.post<{ url: string }>(`/storage-accounts/${a.id}/gdrive/authorize`);
      if (typeof r?.url !== "string" || !isGoogleAuthURL(r.url)) throw new Error("unexpected authorization URL from the server");
      return r;
    },
    // Full-page redirect (no popup to be blocked); Google redirects back to the callback, which returns here.
    onSuccess: (r) => window.location.assign(r.url),
  });
  const needsAuth = a.provider === "gdrive" && !a.secrets_set?.refresh_token;
  const summary = describeAccount(a.provider, a.config ?? {});

  return (
    <li className="flex flex-wrap items-center justify-between gap-4 p-4">
      <div className="min-w-0">
        <div className="font-medium">
          {a.name} <span className="text-xs text-slate-500">{PROVIDERS[a.provider]?.label ?? a.provider}</span>
        </div>
        {summary && <div className="truncate text-sm text-slate-500">{summary}</div>}
        <div className="text-xs text-slate-500">
          {a.retention_days > 0
            ? `Backups older than ${a.retention_days} ${a.retention_days === 1 ? "day" : "days"} are deleted automatically`
            : "Backups are never deleted automatically"}
        </div>
        {a.secrets_unreadable && (
          <div className="mt-1 text-sm text-amber-700">Stored credentials cannot be decrypted; edit the account to re-enter them.</div>
        )}
        {needsAuth && <div className="mt-1 text-sm text-amber-700">Google Drive not authorized yet.</div>}
        {a.last_test_ok === true && (
          <div className="mt-1 text-sm text-green-700">
            Connection OK{" "}
            <span className="text-slate-400" title={a.last_test_at ?? undefined}>
              · {relativeTime(a.last_test_at)}
            </span>
          </div>
        )}
        {a.last_test_ok === false && (
          <div className="mt-1 text-sm text-red-600">
            {a.last_test_message || "Connection test failed"}{" "}
            <span className="text-slate-400" title={a.last_test_at ?? undefined}>
              · {relativeTime(a.last_test_at)}
            </span>
          </div>
        )}
        {a.last_test_ok === null && <div className="mt-1 text-sm text-slate-500">Not tested yet</div>}
        {test.error && (
          <p role="alert" className="mt-1 text-sm text-red-600">
            Test failed: {(test.error as Error).message}
          </p>
        )}
        {authorize.error && (
          <p role="alert" className="mt-1 text-sm text-red-600">
            Authorization failed: {(authorize.error as Error).message}
          </p>
        )}
      </div>
      <div className="flex flex-wrap gap-2">
        {needsAuth && (
          <Button
            type="button"
            size="sm"
            disabled={authorize.isPending || authorize.isSuccess}
            onClick={() => authorize.mutate()}
            aria-label={`Authorize ${a.name}`}
          >
            {authorize.isPending || authorize.isSuccess ? "Redirecting…" : "Authorize"}
          </Button>
        )}
        <Button type="button" variant="outline" size="sm" disabled={test.isPending} onClick={() => test.mutate()} aria-label={`Test ${a.name}`}>
          {test.isPending ? "Testing…" : "Test"}
        </Button>
        <Button type="button" variant="outline" size="sm" onClick={onEdit} aria-label={`Edit ${a.name}`}>
          Edit
        </Button>
        <Button type="button" variant="outline" size="sm" onClick={onDelete} aria-label={`Delete ${a.name}`}>
          Delete
        </Button>
      </div>
    </li>
  );
}

function DeleteDialog({ account, onClose }: { account: StorageAccount; onClose: () => void }) {
  const qc = useQueryClient();
  const remove = useMutation({
    mutationFn: () => api.del(`/storage-accounts/${account.id}`),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: QUERY_KEY });
      onClose();
    },
  });
  const jobs = inUseJobs(remove.error);
  return (
    <Dialog open onOpenChange={(open) => !open && !remove.isPending && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Delete storage account</DialogTitle>
          <DialogDescription>
            Delete <b>{account.name}</b>? Backups already uploaded are not removed from the storage. This cannot be undone.
          </DialogDescription>
        </DialogHeader>
        {remove.error && (
          <div role="alert" className="text-sm text-red-600">
            {jobs && jobs.length > 0 ? (
              <>
                <p>This account is used by these jobs. Remove it from them first:</p>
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

export default function StorageAccounts() {
  const [editing, setEditing] = useState<StorageAccount | "new" | null>(null);
  const [deleting, setDeleting] = useState<StorageAccount | null>(null);
  const [notice, setNotice] = useState<OAuthNotice | null>(readOAuthNotice);
  const q = useQuery({ queryKey: QUERY_KEY, queryFn: () => api.get<StorageAccount[]>("/storage-accounts") });

  useEffect(() => {
    clearOAuthParams(); // one-shot: a reload must not show the notice again
  }, []);

  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between">
        <h1 className="text-xl font-semibold">Storage accounts</h1>
        <Button type="button" onClick={() => setEditing("new")}>
          Add account
        </Button>
      </div>
      {notice && (
        <div
          role={notice.ok ? "status" : "alert"}
          className={`flex items-center justify-between gap-4 rounded-md border p-3 text-sm ${notice.ok ? "border-green-200 bg-green-50 text-green-800" : "border-red-200 bg-red-50 text-red-700"}`}
        >
          <span>{notice.message}</span>
          <Button type="button" variant="ghost" size="sm" onClick={() => setNotice(null)} aria-label="Dismiss">
            ×
          </Button>
        </div>
      )}
      {q.isPending && (
        <div role="status" className="text-sm text-slate-500">
          Loading…
        </div>
      )}
      {q.isError && (
        <p role="alert" className="text-sm text-red-600">
          Could not load storage accounts: {(q.error as Error).message}
        </p>
      )}
      {q.data && (
        <ul className="divide-y rounded-lg border bg-white">
          {q.data.map((a) => (
            <AccountRow key={a.id} a={a} onEdit={() => setEditing(a)} onDelete={() => setDeleting(a)} />
          ))}
          {q.data.length === 0 && <li className="p-6 text-sm text-slate-500">No storage accounts yet.</li>}
        </ul>
      )}
      {editing && (
        <StorageAccountForm
          key={editing === "new" ? "new" : editing.id}
          account={editing === "new" ? null : editing}
          onClose={() => setEditing(null)}
        />
      )}
      {deleting && <DeleteDialog account={deleting} onClose={() => setDeleting(null)} />}
    </div>
  );
}

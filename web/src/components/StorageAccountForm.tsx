import { useRef, useState, type FormEvent, type ReactNode } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ACCOUNT_RETENTION, api, type Provider, type StorageAccount, type StorageTestResult } from "@/lib/api";
import {
  PROVIDERS,
  PROVIDER_KEYS,
  buildPayload,
  defaultValues,
  parseRetention,
  validateAccount,
  valuesFromConfig,
  visibleFields,
  type AccountPayload,
  type Field,
  type FieldErrors,
  type FormValues,
} from "@/lib/providers";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Textarea } from "@/components/ui/textarea";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";

const selectClass =
  "h-8 w-full rounded-lg border border-input bg-transparent px-2.5 text-sm outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50 disabled:opacity-60 aria-invalid:border-destructive";

/** Menyalin teks ke clipboard; fallback execCommand untuk konteks non-HTTPS (clipboard API tidak tersedia). */
async function copyText(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch {
    /* jatuh ke fallback */
  }
  const ta = document.createElement("textarea");
  ta.value = text;
  ta.style.position = "fixed";
  ta.style.opacity = "0";
  document.body.appendChild(ta);
  ta.select();
  try {
    return document.execCommand("copy");
  } catch {
    return false;
  } finally {
    document.body.removeChild(ta);
  }
}

/** Redirect URI OAuth Google Drive dari konfigurasi server, untuk didaftarkan di Google Cloud Console. */
function GDriveRedirectInfo() {
  const { data, isError } = useQuery({
    queryKey: ["gdrive-redirect-uri"],
    queryFn: () => api.get<{ redirect_uri: string }>("/storage-accounts/gdrive/redirect-uri"),
    staleTime: Infinity,
  });
  const [copied, setCopied] = useState<"ok" | "fail" | null>(null);
  const uri = data?.redirect_uri ?? "";

  async function copy() {
    setCopied((await copyText(uri)) ? "ok" : "fail");
    setTimeout(() => setCopied(null), 2000);
  }

  return (
    <div className="space-y-1.5 rounded-md border bg-slate-50 p-2.5">
      <Label htmlFor="gdrive-redirect-uri">Authorized redirect URI</Label>
      <div className="flex gap-2">
        <Input id="gdrive-redirect-uri" readOnly value={isError ? "" : uri} placeholder={isError ? "Unavailable" : "Loading…"} className="font-mono text-xs" />
        <Button type="button" variant="outline" onClick={copy} disabled={!uri}>
          {copied === "ok" ? "Copied" : copied === "fail" ? "Copy failed" : "Copy"}
        </Button>
      </div>
      <p className="text-xs text-slate-500">
        Register this exact URI under Authorized redirect URIs of your OAuth client (type Web application) in Google Cloud Console. Behind a
        reverse proxy, set <code>server.public_url</code>. After saving, use Authorize on the account to grant Google Drive access.
      </p>
    </div>
  );
}

/** Quote untuk shell POSIX: bungkus dengan petik tunggal sehingga path dari input tidak bisa menyisipkan perintah. */
function shQuote(s: string): string {
  return `'${s.replace(/'/g, `'\\''`)}'`;
}

/** Panduan permission folder untuk storage Local (Linux/systemd), dengan perintah siap salin berdasarkan path yang diisi. */
function LocalPermissionInfo({ path }: { path: string }) {
  const dir = path.trim() !== "" && path.trim().startsWith("/") ? path.trim() : "/var/backups/vaultory";
  const q = shQuote(dir);
  const commands = [
    `sudo install -d -o vaultory -g vaultory -m 0700 ${q}`,
    `sudo systemctl edit vaultory   # tambahkan: [Service]  ReadWritePaths=-${dir}`,
    `sudo systemctl daemon-reload && sudo systemctl restart vaultory`,
  ].join("\n");
  const [copied, setCopied] = useState<"ok" | "fail" | null>(null);
  const [open, setOpen] = useState(false);

  async function copy() {
    setCopied((await copyText(commands)) ? "ok" : "fail");
    setTimeout(() => setCopied(null), 2000);
  }

  return (
    <>
      <Button type="button" variant="outline" size="sm" onClick={() => setOpen(true)}>
        Folder permission guide
      </Button>
      {open && (
        <Dialog open onOpenChange={setOpen}>
          <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-lg">
            <DialogHeader>
              <DialogTitle>Folder permission guide</DialogTitle>
              <DialogDescription>What the Local storage folder needs so Vaultory can write backups to it.</DialogDescription>
            </DialogHeader>
            <div className="space-y-3 text-sm text-slate-600">
              <ul className="list-disc space-y-1 pl-4">
                <li>
                  Vaultory creates folders with mode <code>0700</code> and backup files with <code>0600</code>, so only the user running the
                  service can read them. An existing folder keeps its current mode.
                </li>
                <li>
                  The folder must be writable by that user (<code>vaultory</code> in the bundled systemd unit). On Windows, grant the service
                  account Modify rights on the folder.
                </li>
                <li>
                  On Linux with the bundled unit (<code>ProtectSystem=strict</code>), the folder must also be listed in{" "}
                  <code>ReadWritePaths=</code>, otherwise writes fail with “read-only file system”.
                </li>
                <li>
                  Another user or process that needs to read the backups will be blocked by <code>0600</code>; run it as the service user.
                </li>
                <li>
                  Use <strong>Test connection</strong> to verify: it creates the folder and writes a probe file.
                </li>
              </ul>
              <p className="font-medium text-slate-700">Ubuntu / systemd setup</p>
              <pre className="overflow-x-auto whitespace-pre rounded bg-slate-50 p-2 font-mono text-[11px] text-slate-800">{commands}</pre>
              <Button type="button" variant="outline" size="sm" onClick={copy}>
                {copied === "ok" ? "Copied" : copied === "fail" ? "Copy failed" : "Copy commands"}
              </Button>
            </div>
            <DialogFooter>
              <Button type="button" onClick={() => setOpen(false)}>
                Close
              </Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>
      )}
    </>
  );
}

/** A host key presented by an SFTP server, waiting for explicit user confirmation. */
interface PresentedKey {
  fingerprint: string;
  mismatch: boolean;
}

export function StorageAccountForm({ account, onClose }: { account: StorageAccount | null; onClose: () => void }) {
  const qc = useQueryClient();
  const isEdit = account !== null;
  // Unreadable stored secrets are treated as absent: every required secret must be re-entered.
  const secretsSet = isEdit && !account.secrets_unreadable ? account.secrets_set : {};
  const [provider, setProvider] = useState<Provider>(account?.provider ?? "local");
  const [values, setValues] = useState<FormValues>(() =>
    account ? { ...valuesFromConfig(account.provider, account.config ?? {}), name: account.name } : { ...defaultValues("local"), name: "" },
  );
  const [errors, setErrors] = useState<FieldErrors>({});
  // Kept apart from `values`: provider changes reset those, but retention is account-level, not provider-level.
  const [retentionDays, setRetentionDays] = useState(String(account?.retention_days ?? ACCOUNT_RETENTION.default));
  const [presented, setPresented] = useState<PresentedKey | null>(null);
  // Bumped whenever the SFTP target (host/port/provider) changes; a scan or test started for an older target
  // must not offer its host key for trust.
  const targetGen = useRef(0);

  const test = useMutation({
    mutationFn: (input: AccountPayload) =>
      api.post<StorageTestResult>("/storage-accounts/test", isEdit ? { account_id: account.id, ...input } : input),
    onMutate: () => targetGen.current,
    onSuccess: (r, _input, gen) => {
      if (gen !== targetGen.current) return;
      if (r.host_key_fingerprint) setPresented({ fingerprint: r.host_key_fingerprint, mismatch: !!r.host_key_mismatch });
    },
  });
  const scan = useMutation({
    mutationFn: (target: { host: string; port: number }) => api.post<{ fingerprint: string }>("/storage-accounts/sftp-hostkey", target),
    onMutate: () => targetGen.current,
    onSuccess: (r, _target, gen) => {
      if (gen === targetGen.current) setPresented({ fingerprint: r.fingerprint, mismatch: false });
    },
  });
  const save = useMutation({
    mutationFn: (input: AccountPayload) =>
      isEdit ? api.put<StorageAccount>(`/storage-accounts/${account.id}`, input) : api.post<StorageAccount>("/storage-accounts", input),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["storage-accounts"] });
      onClose();
    },
  });
  const busy = test.isPending || save.isPending || scan.isPending;

  function set(key: string, value: string | boolean) {
    const targetChanged = (key === "host" || key === "port") && values[key] !== value;
    setValues((v) => {
      const next = { ...v, [key]: value };
      // A fingerprint trusted for another host/port must never be saved for this one: re-scan and re-trust.
      if (targetChanged && "host_key_fingerprint" in v) next.host_key_fingerprint = "";
      return next;
    });
    setErrors((e) => {
      if (!e[key]) return e;
      const next = { ...e };
      delete next[key];
      return next;
    });
    if (test.data || test.error) test.reset(); // a result for other values would be misleading
    if (targetChanged) {
      // A key presented by a different host/port must not be offered for trust.
      targetGen.current++;
      setPresented(null);
      scan.reset();
    }
  }

  function changeProvider(p: Provider) {
    // Reset provider-specific values so nothing typed for one provider (including secrets) leaks into another.
    setProvider(p);
    targetGen.current++;
    setValues((v) => ({ ...defaultValues(p), name: v.name }));
    setErrors({});
    setPresented(null);
    test.reset();
    scan.reset();
  }

  function check(): boolean {
    const errs = validateAccount(provider, values, { secretsSet });
    if (parseRetention(retentionDays) === null) {
      errs.retention_days = `Enter a whole number of days between 0 and ${ACCOUNT_RETENTION.max}`;
    }
    setErrors(errs);
    return Object.keys(errs).length === 0;
  }

  function runTest() {
    if (busy || !check()) return;
    test.mutate(buildPayload(provider, values));
  }

  function runScan() {
    if (busy) return;
    const host = String(values.host ?? "").trim();
    const port = Number(String(values.port ?? "").trim());
    const errs: FieldErrors = {};
    if (host === "") errs.host = "Host is required";
    if (!Number.isInteger(port) || port < 1 || port > 65535) errs.port = "Port must be between 1 and 65535";
    if (Object.keys(errs).length > 0) {
      setErrors((e) => ({ ...e, ...errs }));
      return;
    }
    setPresented(null);
    scan.mutate({ host, port });
  }

  function trust() {
    if (!presented) return;
    set("host_key_fingerprint", presented.fingerprint);
    setPresented(null);
  }

  function submit(e: FormEvent) {
    e.preventDefault();
    if (busy || !check()) return;
    save.mutate({ ...buildPayload(provider, values), retention_days: parseRetention(retentionDays) ?? ACCOUNT_RETENTION.default });
  }

  const aria = (key: string, hint?: string) => ({
    "aria-invalid": errors[key] ? true : undefined,
    "aria-describedby": [hint ? `acct-${key}-hint` : "", errors[key] ? `acct-${key}-error` : ""].filter(Boolean).join(" ") || undefined,
  });
  const wrap = (key: string, label: string, control: ReactNode, hint?: string) => (
    <div key={key} className="space-y-1">
      <Label htmlFor={`acct-${key}`}>{label}</Label>
      {control}
      {hint && (
        <p id={`acct-${key}-hint`} className="text-xs text-slate-500">
          {hint}
        </p>
      )}
      {errors[key] && (
        <p id={`acct-${key}-error`} className="text-xs text-red-600">
          {errors[key]}
        </p>
      )}
    </div>
  );

  function renderField(f: Field) {
    const id = `acct-${f.key}`;
    const v = values[f.key];
    if (f.type === "checkbox") {
      return (
        <div key={f.key} className="flex items-center gap-2">
          <input id={id} type="checkbox" className="size-4" checked={v === true} onChange={(e) => set(f.key, e.target.checked)} />
          <Label htmlFor={id}>{f.label}</Label>
        </div>
      );
    }
    if (f.type === "select") {
      return wrap(
        f.key,
        f.label,
        <select id={id} className={selectClass} value={String(v ?? "")} onChange={(e) => set(f.key, e.target.value)}>
          {f.options?.map((o) => (
            <option key={o.value} value={o.value}>
              {o.label}
            </option>
          ))}
        </select>,
      );
    }
    const text = typeof v === "string" ? v : "";
    if (f.kind === "secret") {
      const stored = !!secretsSet[f.key];
      let hint = f.hint;
      if (isEdit && account.secrets_unreadable) hint = "Stored credentials cannot be decrypted; enter them again.";
      else if (stored) hint = "Leave blank to keep the stored value.";
      const common = {
        id,
        value: text,
        autoComplete: "new-password",
        spellCheck: false,
        placeholder: stored ? "•••••• (unchanged)" : f.placeholder,
        onChange: (e: { target: { value: string } }) => set(f.key, e.target.value),
        ...aria(f.key, hint),
      };
      return wrap(
        f.key,
        f.label,
        f.type === "textarea" ? <Textarea {...common} rows={5} className="font-mono text-xs" /> : <Input {...common} type="password" />,
        hint,
      );
    }
    const isFingerprint = f.key === "host_key_fingerprint";
    const hint = isFingerprint ? "Compare with the server's real key (e.g. ssh-keygen -lf) before trusting it." : f.hint;
    const input = (
      <Input
        id={id}
        value={text}
        inputMode={f.type === "number" ? "numeric" : undefined}
        placeholder={f.placeholder}
        autoComplete="off"
        spellCheck={false}
        className={isFingerprint ? "font-mono text-xs" : undefined}
        onChange={(e) => set(f.key, e.target.value)}
        {...aria(f.key, hint)}
      />
    );
    if (isFingerprint) {
      return (
        <div key={f.key} className="space-y-2 rounded-md border p-3">
          {wrap(f.key, f.label, input, hint)}
          <Button type="button" variant="outline" size="sm" onClick={runScan} disabled={busy}>
            {scan.isPending ? "Scanning…" : "Scan host key"}
          </Button>
          {scan.error && (
            <p role="alert" className="text-sm text-red-600">
              Scan failed: {(scan.error as Error).message}
            </p>
          )}
          {presented && (
            <div role="status" className="space-y-2 rounded-md bg-slate-50 p-2 text-sm">
              {presented.mismatch ? (
                <p className="font-medium text-red-700">
                  Warning: the server's host key has changed. This can mean a man-in-the-middle attack. Only trust it if you know the
                  key was rotated.
                </p>
              ) : (
                <p>The server presented this host key:</p>
              )}
              <code className="block break-all font-mono text-xs">{presented.fingerprint}</code>
              <div className="flex gap-2">
                <Button type="button" size="sm" variant={presented.mismatch ? "destructive" : "default"} onClick={trust}>
                  Trust this key
                </Button>
                <Button type="button" size="sm" variant="outline" onClick={() => setPresented(null)}>
                  Dismiss
                </Button>
              </div>
            </div>
          )}
        </div>
      );
    }
    return wrap(f.key, f.label, input, hint);
  }

  return (
    <Dialog open onOpenChange={(open) => !open && !save.isPending && onClose()}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{isEdit ? `Edit ${account.name}` : "Add storage account"}</DialogTitle>
          <DialogDescription>Where backups are uploaded. Credentials are stored encrypted and never shown again.</DialogDescription>
        </DialogHeader>
        <form onSubmit={submit} noValidate autoComplete="off" className="space-y-3">
          {wrap(
            "name",
            "Name",
            <Input id="acct-name" value={String(values.name ?? "")} autoComplete="off" onChange={(e) => set("name", e.target.value)} {...aria("name")} />,
          )}
          {wrap(
            "provider",
            "Provider",
            <select
              id="acct-provider"
              aria-describedby={isEdit ? "acct-provider-hint" : undefined}
              className={selectClass}
              value={provider}
              disabled={isEdit}
              onChange={(e) => changeProvider(e.target.value as Provider)}
            >
              {PROVIDER_KEYS.map((p) => (
                <option key={p} value={p}>
                  {PROVIDERS[p].label}
                </option>
              ))}
            </select>,
            isEdit ? "The provider cannot be changed after creation." : undefined,
          )}
          {visibleFields(provider, values).map(renderField)}
          {wrap(
            "retention_days",
            "Keep backups for (days)",
            <Input
              id="acct-retention_days"
              type="number"
              inputMode="numeric"
              min={0}
              max={ACCOUNT_RETENTION.max}
              step={1}
              value={retentionDays}
              className="w-32"
              onChange={(e) => {
                setRetentionDays(e.target.value);
                setErrors((er) => {
                  if (!er.retention_days) return er;
                  const next = { ...er };
                  delete next.retention_days;
                  return next;
                });
              }}
              {...aria("retention_days", "x")}
            />,
            "Backups in this account older than this are deleted automatically (the newest backup of each job is always kept). 0 = never delete. A job's own \"keep days\" overrides this.",
          )}
          {provider === "ftp" && values.tls_mode === "none" && (
            <p className="text-sm text-amber-700">Plain FTP sends the password and backups unencrypted.</p>
          )}
          {provider === "ftp" && values.tls_mode !== "none" && values.tls_insecure_skip_verify === true && (
            <p className="text-sm text-amber-700">Without certificate verification the connection can be intercepted.</p>
          )}
          {provider === "gdrive" && <GDriveRedirectInfo />}
          {provider === "local" && <LocalPermissionInfo path={String(values.base_path ?? "")} />}

          {test.data && (
            <div role="status" className={`rounded-md border p-2 text-sm ${test.data.ok ? "text-green-700" : "text-red-600"}`}>
              {test.data.ok ? "Connection OK" : `Test failed: ${test.data.message}`}
            </div>
          )}
          {test.error && (
            <p role="alert" className="text-sm text-red-600">
              Test failed: {(test.error as Error).message}
            </p>
          )}
          {save.error && (
            <p role="alert" className="text-sm text-red-600">
              {(save.error as Error).message}
            </p>
          )}

          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose} disabled={save.isPending}>
              Cancel
            </Button>
            <Button type="button" variant="secondary" onClick={runTest} disabled={busy}>
              {test.isPending ? "Testing…" : "Test connection"}
            </Button>
            <Button type="submit" disabled={busy}>
              {save.isPending ? "Saving…" : "Save"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

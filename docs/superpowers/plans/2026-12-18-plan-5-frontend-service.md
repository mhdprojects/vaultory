# Vaultory Plan 5 — Frontend, Embedded SPA, and Service Packaging Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Antarmuka web lengkap untuk fitur backup (dashboard, koneksi database + health, akun storage multi-akun, wizard job, riwayat eksekusi real-time), disajikan dari satu binary Go lewat `go:embed`, plus paket layanan Linux (systemd) dan Windows service serta skrip build rilis.

**Architecture:** SPA React (hash router) berbicara dengan `/api/v1` memakai satu klien `fetch` yang menyisipkan header CSRF dan membuka envelope. State server dikelola TanStack Query; event SSE (`/events`) meng-invalidate query yang relevan. Binary Go menyajikan `web/dist` lewat `embed.FS` dengan fallback `index.html`. UI hanya mencakup backup (restore ditunda).

**Tech Stack:** Vite, React 18, TypeScript, Tailwind CSS, shadcn/ui (Radix), TanStack Query, React Router (hash), React Hook Form + Zod, Vitest + Testing Library; Go `embed`, `golang.org/x/sys/windows/svc`.

**Prasyarat:** Plan 1–4c selesai (API tersedia). Node ≥ 20.

**Spec:** `docs/superpowers/specs/2026-12-18-vaultory-backup-design.md` §13.

**Konvensi:** perintah dari `D:\Development\vaultory`; frontend di `web/`. Setiap task frontend: test (Vitest) → gagal → implementasi → lulus → commit. Komponen visual murni diverifikasi dengan test perilaku (render + interaksi), bukan snapshot.

---

## File Structure

| Path | Tanggung jawab |
|---|---|
| `web/` | proyek Vite (`package.json`, `vite.config.ts`, `tailwind.config.ts`, `tsconfig.json`) |
| `web/src/lib/api.ts` | klien fetch + tipe API |
| `web/src/lib/format.ts` | format byte/durasi/waktu relatif |
| `web/src/lib/events.ts` | hook SSE → invalidate query |
| `web/src/components/ui/*` | komponen shadcn (button, input, dialog, badge, table, select, toast) |
| `web/src/components/StatusBadge.tsx` | badge status eksekusi/health/destinasi |
| `web/src/components/Layout.tsx`, `RequireAuth.tsx` | kerangka + guard login |
| `web/src/pages/*` | Login/Setup, Dashboard, Connections, StorageAccounts, Jobs (+wizard), Executions, ExecutionDetail |
| `web/embed.go` | `//go:embed dist` + handler SPA |
| `internal/api/spa.go` | pemasangan handler SPA pada router |
| `deploy/vaultory.service` | unit systemd |
| `cmd/vaultory/service_windows.go`, `service_other.go` | Windows service wrapper |
| `scripts/build.sh`, `scripts/build.ps1` | build frontend + binary lintas platform |

---

### Task 0: Scaffold proyek web

**Files:**
- Create: `web/package.json`, `web/vite.config.ts`, `web/tsconfig.json`, `web/index.html`, `web/tailwind.config.ts`, `web/postcss.config.js`, `web/src/main.tsx`, `web/src/index.css`, `web/src/test/setup.ts`

- [ ] **Step 1: Inisialisasi**

```bash
cd web 2>/dev/null || (mkdir web && cd web)
cd web
npm init -y
npm i react react-dom react-router-dom @tanstack/react-query react-hook-form zod @hookform/resolvers lucide-react clsx tailwind-merge class-variance-authority
npm i -D vite @vitejs/plugin-react typescript @types/react @types/react-dom tailwindcss postcss autoprefixer vitest jsdom @testing-library/react @testing-library/user-event @testing-library/jest-dom
npx tailwindcss init -p --ts
```

- [ ] **Step 2: Konfigurasi**

`web/vite.config.ts`:
```ts
import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";
import path from "path";

export default defineConfig({
  plugins: [react()],
  resolve: { alias: { "@": path.resolve(__dirname, "src") } },
  server: { proxy: { "/api": "http://127.0.0.1:8080" } },
  build: { outDir: "dist", emptyOutDir: true },
  test: { environment: "jsdom", setupFiles: ["./src/test/setup.ts"], globals: true },
});
```
`web/src/test/setup.ts`:
```ts
import "@testing-library/jest-dom/vitest";
```
`web/tailwind.config.ts`: set `content: ["./index.html", "./src/**/*.{ts,tsx}"]`, `darkMode: "class"`. `web/src/index.css`: tiga direktif `@tailwind base; @tailwind components; @tailwind utilities;`. Tambah skrip `package.json`: `"dev": "vite"`, `"build": "tsc --noEmit && vite build"`, `"test": "vitest run"`. Inisialisasi shadcn: `npx shadcn@latest init` (alias `@/components`, `@/lib/utils`), lalu `npx shadcn@latest add button input label dialog badge table select switch textarea tabs card sonner`.

- [ ] **Step 3: Entry point**

`web/src/main.tsx`:
```tsx
import React from "react";
import ReactDOM from "react-dom/client";
import { HashRouter } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import App from "./App";
import "./index.css";

const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 5_000 } } });

ReactDOM.createRoot(document.getElementById("root")!).render(
  <React.StrictMode>
    <QueryClientProvider client={qc}>
      <HashRouter>
        <App />
      </HashRouter>
    </QueryClientProvider>
  </React.StrictMode>,
);
```
`web/index.html` memuat `<div id="root"></div>` dan `<script type="module" src="/src/main.tsx">`. Buat `web/src/App.tsx` sementara: `export default function App() { return <div>Vaultory</div>; }`.

- [ ] **Step 4: Verifikasi dan commit**

Run: `cd web && npm run build && npm test -- --passWithNoTests`
Expected: build menghasilkan `web/dist/index.html`; test berjalan tanpa error.

```bash
git add web
git commit -m "chore(web): scaffold Vite + React + Tailwind + shadcn + Vitest"
```
Pastikan `web/node_modules` dan `web/dist` masuk `.gitignore` (kecuali `web/dist/.gitkeep`, lihat Task 7).

---

### Task 1: Klien API, tipe, dan util format

**Files:**
- Create: `web/src/lib/api.ts`, `web/src/lib/format.ts`
- Test: `web/src/lib/api.test.ts`, `web/src/lib/format.test.ts`

- [ ] **Step 1: Test (gagal dulu)**

`web/src/lib/api.test.ts`:
```ts
import { api, ApiError } from "./api";

function mockFetch(status: number, body: unknown) {
  const f = vi.fn().mockResolvedValue({
    ok: status >= 200 && status < 300,
    status,
    json: async () => body,
  });
  vi.stubGlobal("fetch", f);
  return f;
}

afterEach(() => vi.unstubAllGlobals());

test("unwraps data and sends CSRF header + credentials", async () => {
  const f = mockFetch(200, { data: { hello: "world" }, error: null });
  const out = await api.get<{ hello: string }>("/health");
  expect(out.hello).toBe("world");
  const [url, init] = f.mock.calls[0];
  expect(url).toBe("/api/v1/health");
  expect(init.headers["X-Vaultory-CSRF"]).toBe("1");
  expect(init.credentials).toBe("same-origin");
});

test("POST sends JSON body", async () => {
  const f = mockFetch(200, { data: {} });
  await api.post("/jobs", { name: "x" });
  const init = f.mock.calls[0][1];
  expect(init.method).toBe("POST");
  expect(init.body).toBe(JSON.stringify({ name: "x" }));
  expect(init.headers["Content-Type"]).toBe("application/json");
});

test("throws ApiError with code, message and details", async () => {
  mockFetch(409, { data: null, error: { code: "in_use", message: "used", details: { jobs: ["A"] } } });
  await expect(api.del("/connections/1")).rejects.toMatchObject({
    status: 409,
    code: "in_use",
    message: "used",
    details: { jobs: ["A"] },
  });
});

test("401 raises an event so the app can redirect to login", async () => {
  mockFetch(401, { data: null, error: { code: "unauthorized", message: "no" } });
  const spy = vi.fn();
  window.addEventListener("vaultory:unauthorized", spy);
  await expect(api.get("/jobs")).rejects.toBeInstanceOf(ApiError);
  expect(spy).toHaveBeenCalled();
  window.removeEventListener("vaultory:unauthorized", spy);
});
```
`web/src/lib/format.test.ts`:
```ts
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
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `cd web && npx vitest run src/lib`
Expected: FAIL (modul belum ada)

- [ ] **Step 3: Implementasi**

`web/src/lib/api.ts`:
```ts
export class ApiError extends Error {
  constructor(
    public status: number,
    public code: string,
    message: string,
    public details?: unknown,
  ) {
    super(message);
  }
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = { "X-Vaultory-CSRF": "1" };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const res = await fetch(`/api/v1${path}`, {
    method,
    headers,
    credentials: "same-origin",
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  let payload: any = null;
  try {
    payload = await res.json();
  } catch {
    /* body kosong */
  }
  if (!res.ok) {
    if (res.status === 401) window.dispatchEvent(new Event("vaultory:unauthorized"));
    const e = payload?.error;
    throw new ApiError(res.status, e?.code ?? "error", e?.message ?? `HTTP ${res.status}`, e?.details);
  }
  return payload?.data as T;
}

export const api = {
  get: <T>(p: string) => request<T>("GET", p),
  post: <T>(p: string, b?: unknown) => request<T>("POST", p, b ?? {}),
  put: <T>(p: string, b: unknown) => request<T>("PUT", p, b),
  del: <T>(p: string) => request<T>("DELETE", p),
};

// ---- tipe (mencerminkan JSON dari backend) ----
export type DBType = "postgres" | "mysql" | "mariadb";
export type ExecStatus = "queued" | "running" | "succeeded" | "partial" | "failed" | "cancelled" | "interrupted";
export type DestStatus = "pending" | "uploading" | "succeeded" | "failed" | "skipped";
export type HealthStatus = "healthy" | "degraded" | "unhealthy" | "";

export interface HealthRecord { status: HealthStatus; latency_ms: number; message: string; checked_at: string; server_version?: string; tool_version?: string }
export interface Connection {
  id: string; name: string; db_type: DBType; host: string; port: number; username: string; password_set: boolean;
  database_name: string; tls_mode: string; tool_dir: string; health_enabled: boolean; health_interval_seconds: number;
  health: HealthRecord | null;
}
export type Provider = "local" | "sftp" | "ftp" | "s3" | "r2" | "gdrive";
export interface StorageAccount { id: string; name: string; provider: Provider; config: Record<string, unknown>; secrets_set: Record<string, boolean>; last_test_ok: boolean | null; last_test_at: string | null; last_test_error: string }
export interface JobDestination { account_id: string; remote_dir: string }
export interface Job {
  id: string; name: string; description: string; job_type: "database" | "files"; connection_id?: string; files_config?: unknown;
  zip_level: number; schedule_cron: string; timezone: string; allow_overlap: boolean;
  retention_keep_last: number | null; retention_keep_days: number | null; enabled: boolean; destinations: JobDestination[];
}
export interface Execution {
  id: string; job_id: string; job_name?: string; trigger_type: "manual" | "schedule" | "retry"; status: ExecStatus; stage: string;
  attempt: number; queued_at: string; started_at: string | null; finished_at: string | null; error_message: string;
  files_count: number; bytes_processed: number;
}
export interface Destination {
  id: string; account_id: string; account_name: string; provider: string; object_key: string; status: DestStatus;
  attempts: number; next_retry_at: string | null; bytes_uploaded: number; error_message: string;
}
export interface Artifact { id: string; file_name: string; size_bytes: number; sha256: string; staged: boolean }
export interface ExecutionDetail extends Execution { artifact: Artifact | null; destinations: Destination[] }
export interface LogEntry { id: number; ts: string; level: string; stage: string; message: string }
export interface Dashboard {
  running: number; queued: number; succeeded: number; partial: number; failed: number; last_backup_at: string | null;
  next_run: { at: string; job_name: string } | null; tracked_bytes: number;
  health: { healthy: number; degraded: number; unhealthy: number; unknown: number };
}
```
`web/src/lib/format.ts`:
```ts
export function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  const units = ["KB", "MB", "GB", "TB"];
  let v = n / 1024;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v.toFixed(1)} ${units[i]}`;
}

export function formatDuration(start: string | null, end: string | null): string {
  if (!start || !end) return "—";
  const s = Math.max(0, Math.round((Date.parse(end) - Date.parse(start)) / 1000));
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ${s % 60}s`;
  return `${Math.floor(m / 60)}h ${m % 60}m`;
}

export function relativeTime(iso: string | null, now = Date.now()): string {
  if (!iso) return "never";
  const diffSec = Math.round((Date.parse(iso) - now) / 1000);
  const abs = Math.abs(diffSec);
  const units: [number, Intl.RelativeTimeFormatUnit][] = [[86400, "day"], [3600, "hour"], [60, "minute"]];
  const rtf = new Intl.RelativeTimeFormat("en", { numeric: "always" });
  for (const [sec, unit] of units) {
    if (abs >= sec) return rtf.format(Math.round(diffSec / sec), unit);
  }
  return rtf.format(diffSec, "second");
}
```

- [ ] **Step 4: Jalankan test, commit**

Run: `cd web && npx vitest run src/lib`
Expected: PASS

```bash
git add web
git commit -m "feat(web): typed API client with CSRF/envelope handling and format helpers"
```

---

### Task 2: Auth (setup/login), layout, guard, SSE

**Files:**
- Create: `web/src/lib/events.ts`, `web/src/components/StatusBadge.tsx`, `web/src/components/RequireAuth.tsx`, `web/src/components/Layout.tsx`, `web/src/pages/AuthPage.tsx`; modify `web/src/App.tsx`
- Test: `web/src/components/StatusBadge.test.tsx`, `web/src/lib/events.test.ts`, `web/src/pages/AuthPage.test.tsx`

- [ ] **Step 1: Test (gagal dulu)**

`web/src/components/StatusBadge.test.tsx`:
```tsx
import { render, screen } from "@testing-library/react";
import { StatusBadge } from "./StatusBadge";

test.each([
  ["succeeded", "Succeeded"],
  ["partial", "Partial"],
  ["interrupted", "Interrupted"],
  ["healthy", "Healthy"],
  ["unhealthy", "Unhealthy"],
  ["", "Unknown"],
])("renders %s as %s", (status, label) => {
  render(<StatusBadge status={status} />);
  expect(screen.getByText(label)).toBeInTheDocument();
});
```
`web/src/lib/events.test.ts`:
```ts
import { routeEvent } from "./events";

test("execution events invalidate executions, dashboard and the specific execution", () => {
  expect(routeEvent("execution.updated", { id: "e1" })).toEqual([["executions"], ["execution", "e1"], ["dashboard"]]);
});
test("destination events invalidate the execution detail", () => {
  expect(routeEvent("destination.updated", { execution_id: "e1" })).toEqual([["execution", "e1"]]);
});
test("health events invalidate connections and dashboard", () => {
  expect(routeEvent("health.changed", {})).toEqual([["connections"], ["dashboard"]]);
});
test("unknown events invalidate nothing", () => {
  expect(routeEvent("whatever", {})).toEqual([]);
});
```
`web/src/pages/AuthPage.test.tsx`:
```tsx
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import AuthPage from "./AuthPage";
import { api } from "@/lib/api";

function renderPage() {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter><AuthPage /></MemoryRouter>
    </QueryClientProvider>,
  );
}

test("shows setup form when no user exists and submits it", async () => {
  vi.spyOn(api, "get").mockResolvedValue({ needs_setup: true });
  const post = vi.spyOn(api, "post").mockResolvedValue({});
  renderPage();
  await screen.findByRole("button", { name: /create account/i });
  await userEvent.type(screen.getByLabelText(/username/i), "admin");
  await userEvent.type(screen.getByLabelText(/^password/i), "a-long-password");
  await userEvent.click(screen.getByRole("button", { name: /create account/i }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/auth/setup", { username: "admin", password: "a-long-password" }));
});

test("shows login form otherwise and surfaces server errors", async () => {
  vi.spyOn(api, "get").mockResolvedValue({ needs_setup: false });
  vi.spyOn(api, "post").mockRejectedValue(Object.assign(new Error("invalid credentials"), { status: 401 }));
  renderPage();
  await userEvent.type(await screen.findByLabelText(/username/i), "admin");
  await userEvent.type(screen.getByLabelText(/^password/i), "wrong");
  await userEvent.click(screen.getByRole("button", { name: /sign in/i }));
  expect(await screen.findByText(/invalid credentials/i)).toBeInTheDocument();
});

test("rejects short passwords on setup before calling the API", async () => {
  vi.spyOn(api, "get").mockResolvedValue({ needs_setup: true });
  const post = vi.spyOn(api, "post").mockResolvedValue({});
  renderPage();
  await userEvent.type(await screen.findByLabelText(/username/i), "admin");
  await userEvent.type(screen.getByLabelText(/^password/i), "short");
  await userEvent.click(screen.getByRole("button", { name: /create account/i }));
  expect(await screen.findByText(/at least 12 characters/i)).toBeInTheDocument();
  expect(post).not.toHaveBeenCalled();
});
```
(Panjang minimum password mengikuti validasi backend Plan 1; sesuaikan angka 12 dengan aturan aktual di `auth.Service.Setup`. Jalur status auth mengikuti `GET /auth/status` → `{needs_setup: boolean}`.)

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `cd web && npx vitest run src/components src/lib/events.test.ts src/pages/AuthPage.test.tsx`
Expected: FAIL

- [ ] **Step 3: Implementasi**

`web/src/components/StatusBadge.tsx`:
```tsx
import { Badge } from "@/components/ui/badge";
import { cn } from "@/lib/utils";

const styles: Record<string, string> = {
  succeeded: "bg-green-100 text-green-800",
  healthy: "bg-green-100 text-green-800",
  running: "bg-blue-100 text-blue-800",
  uploading: "bg-blue-100 text-blue-800",
  queued: "bg-slate-100 text-slate-700",
  pending: "bg-slate-100 text-slate-700",
  partial: "bg-amber-100 text-amber-800",
  degraded: "bg-amber-100 text-amber-800",
  interrupted: "bg-amber-100 text-amber-800",
  skipped: "bg-slate-100 text-slate-700",
  cancelled: "bg-slate-100 text-slate-700",
  failed: "bg-red-100 text-red-800",
  unhealthy: "bg-red-100 text-red-800",
};

export function StatusBadge({ status }: { status: string }) {
  const key = status || "unknown";
  const label = key.charAt(0).toUpperCase() + key.slice(1);
  return <Badge variant="outline" className={cn("border-0 font-medium", styles[key] ?? "bg-slate-100 text-slate-700")}>{label}</Badge>;
}
```
`web/src/lib/events.ts`:
```ts
import { useEffect } from "react";
import { useQueryClient } from "@tanstack/react-query";

// routeEvent memetakan event SSE ke query key yang harus di-invalidate.
export function routeEvent(type: string, data: any): string[][] {
  switch (type) {
    case "execution.updated":
      return [["executions"], ["execution", data?.id], ["dashboard"]];
    case "destination.updated":
      return [["execution", data?.execution_id]];
    case "health.changed":
      return [["connections"], ["dashboard"]];
    default:
      return [];
  }
}

const TYPES = ["execution.updated", "destination.updated", "health.changed"];

export function useEventStream(enabled: boolean) {
  const qc = useQueryClient();
  useEffect(() => {
    if (!enabled) return;
    const es = new EventSource("/api/v1/events", { withCredentials: true });
    for (const t of TYPES) {
      es.addEventListener(t, (ev) => {
        let data: unknown = {};
        try {
          data = JSON.parse((ev as MessageEvent).data);
        } catch {
          /* abaikan */
        }
        for (const key of routeEvent(t, data)) qc.invalidateQueries({ queryKey: key });
      });
    }
    return () => es.close();
  }, [enabled, qc]);
}
```
`web/src/components/RequireAuth.tsx`:
```tsx
import { useEffect } from "react";
import { Navigate, Outlet, useNavigate } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api } from "@/lib/api";
import { useEventStream } from "@/lib/events";

export default function RequireAuth() {
  const nav = useNavigate();
  const me = useQuery({ queryKey: ["me"], queryFn: () => api.get<{ username: string }>("/auth/me"), retry: false });
  useEventStream(me.isSuccess);
  useEffect(() => {
    const h = () => nav("/login");
    window.addEventListener("vaultory:unauthorized", h);
    return () => window.removeEventListener("vaultory:unauthorized", h);
  }, [nav]);
  if (me.isLoading) return <div className="p-8 text-sm text-slate-500">Loading…</div>;
  if (me.isError) return <Navigate to="/login" replace />;
  return <Outlet />;
}
```
`web/src/components/Layout.tsx`:
```tsx
import { NavLink, Outlet, useNavigate } from "react-router-dom";
import { useQueryClient } from "@tanstack/react-query";
import { api } from "@/lib/api";
import { Button } from "@/components/ui/button";

const nav = [
  ["/", "Dashboard"],
  ["/jobs", "Jobs"],
  ["/executions", "Executions"],
  ["/connections", "Databases"],
  ["/storage", "Storage"],
] as const;

export default function Layout() {
  const navigate = useNavigate();
  const qc = useQueryClient();
  async function logout() {
    await api.post("/auth/logout");
    qc.clear();
    navigate("/login");
  }
  return (
    <div className="flex min-h-screen">
      <aside className="w-56 border-r bg-slate-50 p-4">
        <div className="mb-6 text-lg font-semibold">Vaultory</div>
        <nav className="flex flex-col gap-1">
          {nav.map(([to, label]) => (
            <NavLink key={to} to={to} end={to === "/"}
              className={({ isActive }) => `rounded px-3 py-2 text-sm ${isActive ? "bg-slate-200 font-medium" : "hover:bg-slate-100"}`}>
              {label}
            </NavLink>
          ))}
        </nav>
        <Button variant="ghost" size="sm" className="mt-8" onClick={logout}>Sign out</Button>
      </aside>
      <main className="flex-1 p-6"><Outlet /></main>
    </div>
  );
}
```
`web/src/pages/AuthPage.tsx`:
```tsx
import { useState } from "react";
import { useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "@/lib/api";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

const MIN_PASSWORD = 12;

export default function AuthPage() {
  const nav = useNavigate();
  const qc = useQueryClient();
  const status = useQuery({ queryKey: ["auth-status"], queryFn: () => api.get<{ needs_setup: boolean }>("/auth/status") });
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  if (status.isLoading) return null;
  const setup = status.data?.needs_setup ?? false;

  async function submit(e: React.FormEvent) {
    e.preventDefault();
    setError("");
    if (setup && password.length < MIN_PASSWORD) {
      setError(`Password must be at least ${MIN_PASSWORD} characters`);
      return;
    }
    setBusy(true);
    try {
      if (setup) await api.post("/auth/setup", { username, password });
      await api.post("/auth/login", { username, password });
      await qc.invalidateQueries({ queryKey: ["me"] });
      nav("/");
    } catch (err: any) {
      setError(err.message ?? "Something went wrong");
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="flex min-h-screen items-center justify-center bg-slate-50">
      <form onSubmit={submit} className="w-80 space-y-4 rounded-lg border bg-white p-6 shadow-sm">
        <h1 className="text-xl font-semibold">{setup ? "Create admin account" : "Sign in"}</h1>
        <div className="space-y-1">
          <Label htmlFor="username">Username</Label>
          <Input id="username" value={username} onChange={(e) => setUsername(e.target.value)} autoComplete="username" />
        </div>
        <div className="space-y-1">
          <Label htmlFor="password">Password</Label>
          <Input id="password" type="password" value={password} onChange={(e) => setPassword(e.target.value)}
            autoComplete={setup ? "new-password" : "current-password"} />
        </div>
        {error && <p role="alert" className="text-sm text-red-600">{error}</p>}
        <Button type="submit" className="w-full" disabled={busy}>{setup ? "Create account" : "Sign in"}</Button>
      </form>
    </div>
  );
}
```
`web/src/App.tsx`:
```tsx
import { Route, Routes } from "react-router-dom";
import RequireAuth from "@/components/RequireAuth";
import Layout from "@/components/Layout";
import AuthPage from "@/pages/AuthPage";
import Dashboard from "@/pages/Dashboard";
import Connections from "@/pages/Connections";
import StorageAccounts from "@/pages/StorageAccounts";
import Jobs from "@/pages/Jobs";
import JobWizard from "@/pages/JobWizard";
import Executions from "@/pages/Executions";
import ExecutionDetailPage from "@/pages/ExecutionDetail";

export default function App() {
  return (
    <Routes>
      <Route path="/login" element={<AuthPage />} />
      <Route element={<RequireAuth />}>
        <Route element={<Layout />}>
          <Route index element={<Dashboard />} />
          <Route path="connections" element={<Connections />} />
          <Route path="storage" element={<StorageAccounts />} />
          <Route path="jobs" element={<Jobs />} />
          <Route path="jobs/new" element={<JobWizard />} />
          <Route path="jobs/:id" element={<JobWizard />} />
          <Route path="executions" element={<Executions />} />
          <Route path="executions/:id" element={<ExecutionDetailPage />} />
        </Route>
      </Route>
    </Routes>
  );
}
```
Halaman lain dibuat di task berikut; sementara buat stub `export default function X() { return null; }` agar kompilasi lolos, lalu ganti di task masing-masing.

- [ ] **Step 4: Jalankan test, commit**

Run: `cd web && npm test && npm run build`
Expected: PASS dan build sukses.

```bash
git add web
git commit -m "feat(web): auth page, layout, route guard, status badges and SSE-driven cache invalidation"
```

---

### Task 3: Dashboard dan halaman Koneksi database (health)

**Files:**
- Create: `web/src/pages/Dashboard.tsx`, `web/src/pages/Connections.tsx`, `web/src/components/ConnectionForm.tsx`
- Test: `web/src/pages/Dashboard.test.tsx`, `web/src/pages/Connections.test.tsx`

- [ ] **Step 1: Test (gagal dulu)**

`web/src/pages/Dashboard.test.tsx`:
```tsx
import { render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import Dashboard from "./Dashboard";
import { api } from "@/lib/api";

test("renders counts, tracked size and next run", async () => {
  vi.spyOn(api, "get").mockResolvedValue({
    running: 1, queued: 2, succeeded: 40, partial: 1, failed: 3, last_backup_at: null,
    next_run: { at: "2099-01-01T00:00:00Z", job_name: "Nightly PG" }, tracked_bytes: 5 * 1024 ** 3,
    health: { healthy: 3, degraded: 1, unhealthy: 2, unknown: 0 },
  });
  render(<QueryClientProvider client={new QueryClient()}><MemoryRouter><Dashboard /></MemoryRouter></QueryClientProvider>);
  expect(await screen.findByText("Nightly PG")).toBeInTheDocument();
  expect(screen.getByText("5.0 GB")).toBeInTheDocument();
  expect(screen.getByTestId("stat-failed")).toHaveTextContent("3");
  expect(screen.getByTestId("health-unhealthy")).toHaveTextContent("2");
  expect(screen.getByText(/never/i)).toBeInTheDocument(); // last backup belum ada
});
```
`web/src/pages/Connections.test.tsx`:
```tsx
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import Connections from "./Connections";
import { api } from "@/lib/api";

const conn = {
  id: "c1", name: "prod-pg", db_type: "postgres", host: "db.local", port: 5432, username: "backup", password_set: true,
  database_name: "appdb", tls_mode: "disable", tool_dir: "", health_enabled: true, health_interval_seconds: 300,
  health: { status: "unhealthy", latency_ms: 0, message: "cannot connect: refused", checked_at: "2026-01-01T00:00:00Z" },
};

function renderPage() {
  return render(<QueryClientProvider client={new QueryClient()}><Connections /></QueryClientProvider>);
}

test("lists connections with health status and message", async () => {
  vi.spyOn(api, "get").mockResolvedValue([conn]);
  renderPage();
  expect(await screen.findByText("prod-pg")).toBeInTheDocument();
  expect(screen.getByText("Unhealthy")).toBeInTheDocument();
  expect(screen.getByText(/cannot connect: refused/)).toBeInTheDocument();
});

test("'Check now' triggers a health check", async () => {
  vi.spyOn(api, "get").mockResolvedValue([conn]);
  const post = vi.spyOn(api, "post").mockResolvedValue({ status: "healthy" });
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: /check now/i }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/connections/c1/health-check"));
});

test("create form requires a password and tests credentials before saving", async () => {
  vi.spyOn(api, "get").mockResolvedValue([]);
  const post = vi.spyOn(api, "post").mockResolvedValue({ status: "healthy", message: "ok", latency_ms: 4 });
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: /add database/i }));
  await userEvent.type(screen.getByLabelText(/^name/i), "pg1");
  await userEvent.type(screen.getByLabelText(/host/i), "db.local");
  await userEvent.type(screen.getByLabelText(/username/i), "u");
  await userEvent.type(screen.getByLabelText(/database name/i), "d");
  await userEvent.click(screen.getByRole("button", { name: /test connection/i }));
  expect(await screen.findByText(/password is required/i)).toBeInTheDocument();
  await userEvent.type(screen.getByLabelText(/^password/i), "pw");
  await userEvent.click(screen.getByRole("button", { name: /test connection/i }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/connections/test", expect.objectContaining({ host: "db.local", password: "pw" })));
  expect(await screen.findByText(/healthy/i)).toBeInTheDocument();
});
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `cd web && npx vitest run src/pages/Dashboard.test.tsx src/pages/Connections.test.tsx`
Expected: FAIL

- [ ] **Step 3: Implementasi**

`web/src/pages/Dashboard.tsx`:
```tsx
import { useQuery } from "@tanstack/react-query";
import { Dashboard as Dash, api } from "@/lib/api";
import { formatBytes, relativeTime } from "@/lib/format";

function Stat({ id, label, value }: { id: string; label: string; value: number }) {
  return (
    <div className="rounded-lg border bg-white p-4">
      <div className="text-xs uppercase text-slate-500">{label}</div>
      <div data-testid={`stat-${id}`} className="text-2xl font-semibold">{value}</div>
    </div>
  );
}

export default function Dashboard() {
  const q = useQuery({ queryKey: ["dashboard"], queryFn: () => api.get<Dash>("/dashboard") });
  if (!q.data) return <div className="text-sm text-slate-500">Loading…</div>;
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
          <div>{relativeTime(d.last_backup_at)}</div>
        </div>
        <div className="rounded-lg border bg-white p-4">
          <div className="text-xs uppercase text-slate-500">Next run</div>
          {d.next_run ? <div><div>{d.next_run.job_name}</div><div className="text-sm text-slate-500">{relativeTime(d.next_run.at)}</div></div> : <div>No schedule</div>}
        </div>
        <div className="rounded-lg border bg-white p-4">
          <div className="text-xs uppercase text-slate-500">Stored</div>
          <div>{formatBytes(d.tracked_bytes)}</div>
        </div>
      </div>
      <div className="rounded-lg border bg-white p-4">
        <div className="mb-2 text-xs uppercase text-slate-500">Database health</div>
        <div className="flex gap-6 text-sm">
          <span>Healthy <b data-testid="health-healthy">{d.health.healthy}</b></span>
          <span>Degraded <b data-testid="health-degraded">{d.health.degraded}</b></span>
          <span>Unhealthy <b data-testid="health-unhealthy">{d.health.unhealthy}</b></span>
          <span>Unknown <b>{d.health.unknown}</b></span>
        </div>
      </div>
    </div>
  );
}
```
`web/src/components/ConnectionForm.tsx` — form dalam `Dialog`; kolom: name, db_type (select), host, port (opsional), username, password (wajib saat membuat; kosong = tidak diubah saat edit), database_name, tls_mode, health_interval_seconds. Validasi Zod: name/host/username/database_name wajib; password wajib bila `mode === "create"`. Tombol "Test connection" memanggil `api.post("/connections/test", values)` dan menampilkan `StatusBadge` + `message` + `latency_ms`; tombol "Save" memanggil `post("/connections", values)` atau `put("/connections/:id", values)` lalu menutup dialog dan meng-invalidate `["connections"]`. Pesan error validasi: `"Password is required"` dst. (label memakai `<Label htmlFor>` agar `getByLabelText` bekerja; label password persis "Password", nama basis data "Database name").

`web/src/pages/Connections.tsx`:
```tsx
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Connection, api } from "@/lib/api";
import { Button } from "@/components/ui/button";
import { StatusBadge } from "@/components/StatusBadge";
import { ConnectionForm } from "@/components/ConnectionForm";
import { relativeTime } from "@/lib/format";

export default function Connections() {
  const qc = useQueryClient();
  const [editing, setEditing] = useState<Connection | "new" | null>(null);
  const q = useQuery({ queryKey: ["connections"], queryFn: () => api.get<Connection[]>("/connections") });
  const check = useMutation({
    mutationFn: (id: string) => api.post(`/connections/${id}/health-check`),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["connections"] }),
  });
  const remove = useMutation({
    mutationFn: (id: string) => api.del(`/connections/${id}`),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["connections"] }),
  });

  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between">
        <h1 className="text-xl font-semibold">Databases</h1>
        <Button onClick={() => setEditing("new")}>Add database</Button>
      </div>
      {remove.error && <p role="alert" className="text-sm text-red-600">{(remove.error as Error).message}</p>}
      <div className="divide-y rounded-lg border bg-white">
        {(q.data ?? []).map((c) => (
          <div key={c.id} className="flex items-center justify-between gap-4 p-4">
            <div>
              <div className="font-medium">{c.name} <span className="text-xs text-slate-500">{c.db_type}</span></div>
              <div className="text-sm text-slate-500">{c.username}@{c.host}:{c.port}/{c.database_name}</div>
              {c.health && (
                <div className="mt-1 flex items-center gap-2 text-sm">
                  <StatusBadge status={c.health.status} />
                  <span>{c.health.message}</span>
                  <span className="text-slate-400">{c.health.latency_ms} ms · {relativeTime(c.health.checked_at)}</span>
                </div>
              )}
            </div>
            <div className="flex gap-2">
              <Button variant="outline" size="sm" onClick={() => check.mutate(c.id)}>Check now</Button>
              <Button variant="outline" size="sm" onClick={() => setEditing(c)}>Edit</Button>
              <Button variant="outline" size="sm" onClick={() => remove.mutate(c.id)}>Delete</Button>
            </div>
          </div>
        ))}
        {q.data?.length === 0 && <div className="p-6 text-sm text-slate-500">No databases yet.</div>}
      </div>
      {editing && <ConnectionForm connection={editing === "new" ? null : editing} onClose={() => setEditing(null)} />}
    </div>
  );
}
```

- [ ] **Step 4: Jalankan test, commit**

Run: `cd web && npm test && npm run build`
Expected: PASS dan build sukses.

```bash
git add web
git commit -m "feat(web): dashboard and database connections page with health status and pre-save test"
```

---

### Task 4: Halaman akun storage (multi-akun, SFTP host key, GDrive authorize)

**Files:**
- Create: `web/src/pages/StorageAccounts.tsx`, `web/src/components/StorageAccountForm.tsx`, `web/src/lib/providers.ts`
- Test: `web/src/lib/providers.test.ts`, `web/src/pages/StorageAccounts.test.tsx`

- [ ] **Step 1: Test (gagal dulu)**

`web/src/lib/providers.test.ts`:
```ts
import { PROVIDERS, buildPayload } from "./providers";

test("every provider declares fields and a label", () => {
  for (const key of ["local", "sftp", "ftp", "s3", "r2", "gdrive"]) {
    expect(PROVIDERS[key as keyof typeof PROVIDERS].label).toBeTruthy();
    expect(PROVIDERS[key as keyof typeof PROVIDERS].fields.length).toBeGreaterThan(0);
  }
});

test("buildPayload splits config and secrets and converts numbers", () => {
  const p = buildPayload("sftp", {
    name: "nas", host: "h", port: "2222", username: "u", base_path: "/b", host_key_sha256: "SHA256:x", password: "pw",
  });
  expect(p.name).toBe("nas");
  expect(p.provider).toBe("sftp");
  expect(p.config).toEqual({ host: "h", port: 2222, username: "u", base_path: "/b", host_key_sha256: "SHA256:x" });
  expect(p.secrets).toEqual({ password: "pw" });
});

test("empty secret values are omitted so existing secrets are kept on update", () => {
  const p = buildPayload("s3", { name: "b", bucket: "bk", region: "us-east-1", access_key: "AK", secret_key: "" });
  expect(p.secrets).toEqual({ access_key: "AK" });
});
```
`web/src/pages/StorageAccounts.test.tsx`:
```tsx
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import StorageAccounts from "./StorageAccounts";
import { api } from "@/lib/api";

const accounts = [
  { id: "a1", name: "gdrive-1", provider: "gdrive", config: {}, secrets_set: { refresh_token: true }, last_test_ok: true, last_test_at: null, last_test_error: "" },
  { id: "a2", name: "gdrive-2", provider: "gdrive", config: {}, secrets_set: {}, last_test_ok: null, last_test_at: null, last_test_error: "" },
  { id: "a3", name: "nas", provider: "sftp", config: { host: "h" }, secrets_set: { password: true }, last_test_ok: false, last_test_at: null, last_test_error: "auth failed" },
];

function renderPage() {
  return render(<QueryClientProvider client={new QueryClient()}><StorageAccounts /></QueryClientProvider>);
}

test("shows multiple accounts of the same provider side by side", async () => {
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  renderPage();
  expect(await screen.findByText("gdrive-1")).toBeInTheDocument();
  expect(screen.getByText("gdrive-2")).toBeInTheDocument();
  expect(screen.getByText("nas")).toBeInTheDocument();
  expect(screen.getByText(/auth failed/)).toBeInTheDocument();
});

test("Test button calls the per-account test endpoint", async () => {
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  const post = vi.spyOn(api, "post").mockResolvedValue({ ok: true });
  renderPage();
  const buttons = await screen.findAllByRole("button", { name: /^test$/i });
  await userEvent.click(buttons[2]);
  await waitFor(() => expect(post).toHaveBeenCalledWith("/storage-accounts/a3/test"));
});

test("a Google Drive account without a refresh token offers Authorize", async () => {
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  const post = vi.spyOn(api, "post").mockResolvedValue({ url: "https://accounts.google.com/o/oauth2/auth?x=1" });
  const assign = vi.fn();
  vi.stubGlobal("location", { ...window.location, assign });
  renderPage();
  const authorize = await screen.findByRole("button", { name: /authorize/i });
  await userEvent.click(authorize);
  await waitFor(() => expect(post).toHaveBeenCalledWith("/storage-accounts/a2/gdrive/authorize"));
  await waitFor(() => expect(assign).toHaveBeenCalledWith("https://accounts.google.com/o/oauth2/auth?x=1"));
  vi.unstubAllGlobals();
});
```
(Bentuk respons `authorize` mengikuti handler Plan 3 Task 9: `{url}`; sesuaikan bila nama field berbeda.)

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `cd web && npx vitest run src/lib/providers.test.ts src/pages/StorageAccounts.test.tsx`
Expected: FAIL

- [ ] **Step 3: Implementasi**

`web/src/lib/providers.ts` — definisi deklaratif field per provider (dipakai form dan `buildPayload`):
```ts
import type { Provider } from "./api";

export interface Field {
  key: string;
  label: string;
  kind: "config" | "secret";
  type?: "text" | "password" | "number" | "textarea" | "checkbox";
  required?: boolean;
  placeholder?: string;
}

export const PROVIDERS: Record<Provider, { label: string; fields: Field[] }> = {
  local: { label: "Local folder", fields: [{ key: "base_path", label: "Base path", kind: "config", required: true }] },
  sftp: {
    label: "SFTP",
    fields: [
      { key: "host", label: "Host", kind: "config", required: true },
      { key: "port", label: "Port", kind: "config", type: "number", placeholder: "22" },
      { key: "username", label: "Username", kind: "config", required: true },
      { key: "base_path", label: "Base path", kind: "config", required: true },
      { key: "host_key_sha256", label: "Host key fingerprint", kind: "config", required: true, placeholder: "SHA256:…" },
      { key: "password", label: "Password", kind: "secret", type: "password" },
      { key: "private_key", label: "Private key", kind: "secret", type: "textarea" },
      { key: "passphrase", label: "Key passphrase", kind: "secret", type: "password" },
    ],
  },
  ftp: {
    label: "FTP / FTPS",
    fields: [
      { key: "host", label: "Host", kind: "config", required: true },
      { key: "port", label: "Port", kind: "config", type: "number", placeholder: "21" },
      { key: "username", label: "Username", kind: "config", required: true },
      { key: "base_path", label: "Base path", kind: "config", required: true },
      { key: "tls", label: "FTPS (TLS)", kind: "config", type: "checkbox" },
      { key: "password", label: "Password", kind: "secret", type: "password", required: true },
    ],
  },
  s3: {
    label: "Amazon S3 / compatible",
    fields: [
      { key: "bucket", label: "Bucket", kind: "config", required: true },
      { key: "region", label: "Region", kind: "config", required: true },
      { key: "endpoint", label: "Endpoint (optional)", kind: "config" },
      { key: "prefix", label: "Prefix", kind: "config" },
      { key: "access_key", label: "Access key", kind: "secret", required: true },
      { key: "secret_key", label: "Secret key", kind: "secret", type: "password", required: true },
    ],
  },
  r2: {
    label: "Cloudflare R2",
    fields: [
      { key: "account_id", label: "Account ID", kind: "config", required: true },
      { key: "bucket", label: "Bucket", kind: "config", required: true },
      { key: "prefix", label: "Prefix", kind: "config" },
      { key: "access_key", label: "Access key", kind: "secret", required: true },
      { key: "secret_key", label: "Secret key", kind: "secret", type: "password", required: true },
    ],
  },
  gdrive: {
    label: "Google Drive",
    fields: [
      { key: "folder_name", label: "Folder name", kind: "config", placeholder: "Vaultory" },
      { key: "client_id", label: "OAuth client ID", kind: "config", required: true },
      { key: "client_secret", label: "OAuth client secret", kind: "secret", type: "password", required: true },
    ],
  },
};

const NUMERIC = new Set(["port"]);

// buildPayload memisahkan nilai form menjadi {name, provider, config, secrets}.
// Secret kosong dihilangkan sehingga secret lama dipertahankan oleh backend saat update.
export function buildPayload(provider: Provider, values: Record<string, string | boolean>) {
  const config: Record<string, unknown> = {};
  const secrets: Record<string, string> = {};
  for (const f of PROVIDERS[provider].fields) {
    const v = values[f.key];
    if (v === undefined || v === "" || v === false) continue;
    if (f.kind === "secret") secrets[f.key] = String(v);
    else config[f.key] = NUMERIC.has(f.key) ? Number(v) : v;
  }
  return { name: String(values.name ?? ""), provider, config, secrets };
}
```
`web/src/components/StorageAccountForm.tsx` — `Dialog` dengan: nama, select provider (disabled saat edit karena provider immutable), field dinamis dari `PROVIDERS[provider].fields` (checkbox untuk `type: "checkbox"`, textarea untuk `textarea`). Untuk secret yang sudah tersimpan saat edit, tampilkan placeholder "•••••• (unchanged)". Untuk provider `sftp`, tombol "Scan host key" memanggil `api.post("/storage-accounts/sftp-hostkey", {host, port})`, menampilkan fingerprint, dan tombol "Trust this key" mengisi `host_key_sha256` (user harus mengonfirmasi eksplisit; jangan terisi otomatis). Tombol "Test" memanggil `/storage-accounts/test` dengan payload dan menampilkan hasil. "Save" memanggil `post`/`put` lalu meng-invalidate `["storage-accounts"]`.

`web/src/pages/StorageAccounts.tsx`:
```tsx
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { StorageAccount, api } from "@/lib/api";
import { PROVIDERS } from "@/lib/providers";
import { Button } from "@/components/ui/button";
import { StorageAccountForm } from "@/components/StorageAccountForm";

export default function StorageAccounts() {
  const qc = useQueryClient();
  const [editing, setEditing] = useState<StorageAccount | "new" | null>(null);
  const q = useQuery({ queryKey: ["storage-accounts"], queryFn: () => api.get<StorageAccount[]>("/storage-accounts") });
  const refresh = () => qc.invalidateQueries({ queryKey: ["storage-accounts"] });
  const test = useMutation({ mutationFn: (id: string) => api.post(`/storage-accounts/${id}/test`), onSettled: refresh });
  const remove = useMutation({ mutationFn: (id: string) => api.del(`/storage-accounts/${id}`), onSuccess: refresh });
  const authorize = useMutation({
    mutationFn: (id: string) => api.post<{ url: string }>(`/storage-accounts/${id}/gdrive/authorize`),
    onSuccess: (r) => window.location.assign(r.url),
  });

  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between">
        <h1 className="text-xl font-semibold">Storage accounts</h1>
        <Button onClick={() => setEditing("new")}>Add account</Button>
      </div>
      {remove.error && <p role="alert" className="text-sm text-red-600">{(remove.error as Error).message}</p>}
      <div className="divide-y rounded-lg border bg-white">
        {(q.data ?? []).map((a) => (
          <div key={a.id} className="flex items-center justify-between gap-4 p-4">
            <div>
              <div className="font-medium">{a.name} <span className="text-xs text-slate-500">{PROVIDERS[a.provider]?.label ?? a.provider}</span></div>
              {a.last_test_ok === true && <div className="text-sm text-green-700">Connection OK</div>}
              {a.last_test_ok === false && <div className="text-sm text-red-600">{a.last_test_error}</div>}
              {a.last_test_ok === null && <div className="text-sm text-slate-500">Not tested yet</div>}
            </div>
            <div className="flex gap-2">
              {a.provider === "gdrive" && !a.secrets_set?.refresh_token && (
                <Button size="sm" onClick={() => authorize.mutate(a.id)}>Authorize</Button>
              )}
              <Button variant="outline" size="sm" onClick={() => test.mutate(a.id)}>Test</Button>
              <Button variant="outline" size="sm" onClick={() => setEditing(a)}>Edit</Button>
              <Button variant="outline" size="sm" onClick={() => remove.mutate(a.id)}>Delete</Button>
            </div>
          </div>
        ))}
        {q.data?.length === 0 && <div className="p-6 text-sm text-slate-500">No storage accounts yet.</div>}
      </div>
      {editing && <StorageAccountForm account={editing === "new" ? null : editing} onClose={() => setEditing(null)} />}
    </div>
  );
}
```
Setelah redirect balik dari Google (`/?oauth=ok#/storage-accounts` atau `?oauth=error&message=...` dari callback Plan 3), `StorageAccounts` membaca query string saat mount, menampilkan notifikasi (toast) sukses/gagal, lalu membersihkan query dengan `history.replaceState`.

- [ ] **Step 4: Jalankan test, commit**

Run: `cd web && npm test && npm run build`
Expected: PASS dan build sukses.

```bash
git add web
git commit -m "feat(web): multi-account storage page with SFTP host key confirmation and Google Drive authorize"
```

---

### Task 5: Job (daftar + wizard) dan eksekusi (daftar + detail real-time)

**Files:**
- Create: `web/src/lib/cron.ts`, `web/src/pages/Jobs.tsx`, `web/src/pages/JobWizard.tsx`, `web/src/pages/Executions.tsx`, `web/src/pages/ExecutionDetail.tsx`
- Test: `web/src/lib/cron.test.ts`, `web/src/pages/JobWizard.test.tsx`, `web/src/pages/ExecutionDetail.test.tsx`

- [ ] **Step 1: Test (gagal dulu)**

`web/src/lib/cron.test.ts`:
```ts
import { SCHEDULE_PRESETS, describeCron } from "./cron";

test("presets map to cron expressions", () => {
  expect(SCHEDULE_PRESETS.find((p) => p.id === "daily")!.cron("23:30")).toBe("30 23 * * *");
  expect(SCHEDULE_PRESETS.find((p) => p.id === "hourly")!.cron("")).toBe("0 * * * *");
  expect(SCHEDULE_PRESETS.find((p) => p.id === "weekly")!.cron("02:00")).toBe("0 2 * * 0");
});

test("describeCron recognises presets and falls back to the raw expression", () => {
  expect(describeCron("")).toBe("Manual only");
  expect(describeCron("30 23 * * *")).toBe("Daily at 23:30");
  expect(describeCron("0 * * * *")).toBe("Every hour");
  expect(describeCron("*/5 * * * 1-5")).toBe("*/5 * * * 1-5");
});
```
`web/src/pages/JobWizard.test.tsx`:
```tsx
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import JobWizard from "./JobWizard";
import { api } from "@/lib/api";

const conns = [{ id: "c1", name: "prod-pg", db_type: "postgres" }];
const accs = [
  { id: "a1", name: "gdrive-1", provider: "gdrive" },
  { id: "a2", name: "gdrive-2", provider: "gdrive" },
];

function setup() {
  vi.spyOn(api, "get").mockImplementation(async (p: string) => (p.startsWith("/connections") ? conns : accs) as any);
  const post = vi.spyOn(api, "post").mockResolvedValue({ id: "j1" });
  render(<QueryClientProvider client={new QueryClient()}><MemoryRouter><JobWizard /></MemoryRouter></QueryClientProvider>);
  return post;
}

test("creates a database job that targets a chosen account of a shared provider", async () => {
  const post = setup();
  await userEvent.type(await screen.findByLabelText(/job name/i), "Nightly PG");
  await userEvent.selectOptions(screen.getByLabelText(/database/i), "c1");
  await userEvent.click(screen.getByLabelText(/gdrive-2/i)); // pilih akun GDrive kedua, bukan yang pertama
  await userEvent.click(screen.getByRole("button", { name: /save job/i }));
  await waitFor(() => expect(post).toHaveBeenCalled());
  const [path, body] = post.mock.calls[0] as [string, any];
  expect(path).toBe("/jobs");
  expect(body).toMatchObject({ name: "Nightly PG", job_type: "database", connection_id: "c1" });
  expect(body.destinations).toEqual([{ account_id: "a2", remote_dir: "" }]);
});

test("blocks saving without a destination", async () => {
  const post = setup();
  await userEvent.type(await screen.findByLabelText(/job name/i), "X");
  await userEvent.selectOptions(screen.getByLabelText(/database/i), "c1");
  await userEvent.click(screen.getByRole("button", { name: /save job/i }));
  expect(await screen.findByText(/select at least one destination/i)).toBeInTheDocument();
  expect(post).not.toHaveBeenCalled();
});

test("schedule preset produces a cron expression with the chosen timezone", async () => {
  const post = setup();
  await userEvent.type(await screen.findByLabelText(/job name/i), "Nightly");
  await userEvent.selectOptions(screen.getByLabelText(/database/i), "c1");
  await userEvent.click(screen.getByLabelText(/gdrive-1/i));
  await userEvent.selectOptions(screen.getByLabelText(/schedule/i), "daily");
  await userEvent.clear(screen.getByLabelText(/time/i));
  await userEvent.type(screen.getByLabelText(/time/i), "23:30");
  await userEvent.click(screen.getByRole("button", { name: /save job/i }));
  await waitFor(() => expect(post).toHaveBeenCalled());
  expect((post.mock.calls[0][1] as any).schedule_cron).toBe("30 23 * * *");
});
```
`web/src/pages/ExecutionDetail.test.tsx`:
```tsx
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import ExecutionDetailPage from "./ExecutionDetail";
import { api } from "@/lib/api";

const detail = {
  id: "e1", job_id: "j1", job_name: "Nightly PG", trigger_type: "manual", status: "partial", stage: "", attempt: 1,
  queued_at: "2026-01-01T00:00:00Z", started_at: "2026-01-01T00:00:01Z", finished_at: "2026-01-01T00:01:00Z",
  error_message: "1 of 2 destinations failed: gdrive-2", files_count: 0, bytes_processed: 0,
  artifact: { id: "a", file_name: "nightly-pg-20260101-000000.zip", size_bytes: 2048, sha256: "abc", staged: true },
  destinations: [
    { id: "d1", account_id: "a1", account_name: "gdrive-1", provider: "gdrive", object_key: "k", status: "succeeded", attempts: 1, next_retry_at: null, bytes_uploaded: 2048, error_message: "" },
    { id: "d2", account_id: "a2", account_name: "gdrive-2", provider: "gdrive", object_key: "k", status: "failed", attempts: 3, next_retry_at: null, bytes_uploaded: 0, error_message: "quota exceeded" },
  ],
};

function renderPage() {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter initialEntries={["/executions/e1"]}>
        <Routes><Route path="/executions/:id" element={<ExecutionDetailPage />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

test("shows per-destination status and offers retry upload for partial runs", async () => {
  vi.spyOn(api, "get").mockImplementation(async (p: string) => (p.endsWith("/logs") ? [{ id: 1, ts: "2026-01-01T00:00:02Z", level: "error", stage: "uploading", message: "upload to gdrive-2 failed" }] : detail) as any);
  const post = vi.spyOn(api, "post").mockResolvedValue({});
  renderPage();
  expect(await screen.findByText("gdrive-1")).toBeInTheDocument();
  expect(screen.getByText("quota exceeded")).toBeInTheDocument();
  expect(screen.getByText(/upload to gdrive-2 failed/)).toBeInTheDocument();
  await userEvent.click(screen.getByRole("button", { name: /retry upload/i }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/executions/e1/retry-upload"));
});

test("running executions offer cancel instead of retry", async () => {
  vi.spyOn(api, "get").mockImplementation(async (p: string) => (p.endsWith("/logs") ? [] : { ...detail, status: "running", stage: "uploading", finished_at: null, error_message: "" }) as any);
  const post = vi.spyOn(api, "post").mockResolvedValue({});
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: /cancel/i }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/executions/e1/cancel"));
  expect(screen.queryByRole("button", { name: /retry upload/i })).not.toBeInTheDocument();
});

test("retry upload is hidden when the staged artifact is gone", async () => {
  vi.spyOn(api, "get").mockImplementation(async (p: string) => (p.endsWith("/logs") ? [] : { ...detail, artifact: { ...detail.artifact, staged: false } }) as any);
  renderPage();
  await screen.findByText("gdrive-1");
  expect(screen.queryByRole("button", { name: /retry upload/i })).not.toBeInTheDocument();
});
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `cd web && npx vitest run src/lib/cron.test.ts src/pages/JobWizard.test.tsx src/pages/ExecutionDetail.test.tsx`
Expected: FAIL

- [ ] **Step 3: Implementasi util cron**

`web/src/lib/cron.ts`:
```ts
export interface Preset {
  id: string;
  label: string;
  needsTime: boolean;
  cron: (hhmm: string) => string;
}

function hm(hhmm: string): [number, number] {
  const [h, m] = hhmm.split(":").map(Number);
  return [Number.isFinite(h) ? h : 0, Number.isFinite(m) ? m : 0];
}

export const SCHEDULE_PRESETS: Preset[] = [
  { id: "manual", label: "Manual only", needsTime: false, cron: () => "" },
  { id: "hourly", label: "Every hour", needsTime: false, cron: () => "0 * * * *" },
  { id: "daily", label: "Daily", needsTime: true, cron: (t) => { const [h, m] = hm(t); return `${m} ${h} * * *`; } },
  { id: "weekly", label: "Weekly (Sunday)", needsTime: true, cron: (t) => { const [h, m] = hm(t); return `${m} ${h} * * 0`; } },
  { id: "custom", label: "Custom cron", needsTime: false, cron: () => "" },
];

export function describeCron(expr: string): string {
  if (!expr) return "Manual only";
  if (expr === "0 * * * *") return "Every hour";
  const daily = /^(\d{1,2}) (\d{1,2}) \* \* \*$/.exec(expr);
  if (daily) return `Daily at ${daily[2].padStart(2, "0")}:${daily[1].padStart(2, "0")}`;
  return expr;
}
```

- [ ] **Step 4: Implementasi halaman**

`web/src/pages/Jobs.tsx`: tabel job (nama, tipe, `describeCron(schedule_cron)` + timezone, jumlah destinasi, toggle enabled melalui `put`), tombol "Run now" → `api.post("/jobs/:id/run")` lalu toast + navigasi ke `/executions/<id>`, "Edit" → `/jobs/:id`, "Delete" (menampilkan pesan 409 `busy`), tombol "New job" → `/jobs/new`. Error 409 `overlap` pada Run ditampilkan sebagai "Job already has a queued or running execution".

`web/src/pages/JobWizard.tsx` — satu halaman form (bukan multi-langkah) dengan bagian: **Basic** (`Job name`, deskripsi, tipe `database|files` — default `database`), **Source** (untuk database: `<select aria-label="Database">` dari `/connections`; untuk files: textarea daftar path satu per baris + exclude patterns → disusun menjadi `files_config = {paths:[…], excludes:[…]}` sesuai skema `files.Config` Plan 2), **Destinations** (daftar semua akun dari `/storage-accounts` sebagai checkbox berlabel nama akun — sehingga dua akun sejenis dapat dibedakan — dengan input `remote_dir` opsional per akun terpilih), **Schedule** (`<select aria-label="Schedule">` dari `SCHEDULE_PRESETS`, `<input aria-label="Time" type="time">` bila `needsTime`, input cron bila `custom`, `Timezone` default `Intl.DateTimeFormat().resolvedOptions().timeZone`), **Options** (zip level 0–9 default 6, allow overlap, retention keep last/keep days — kosong = tanpa batas). "Save job": validasi sisi klien (nama wajib, sumber wajib, ≥1 destinasi dengan pesan `Select at least one destination`), lalu `post("/jobs", payload)` atau `put("/jobs/:id", payload)` bila route punya `:id` (muat job dengan `get("/jobs/:id")` dan isi form). Setelah sukses: invalidate `["jobs"]` dan navigasi ke `/jobs`. Payload destinasi: `[{account_id, remote_dir}]`; nilai opsional kosong dikirim `null`/dihilangkan sesuai `jobs.Input`. Untuk edit, tampilkan tombol "Preview retention" (`GET /jobs/:id/retention-preview`) yang menampilkan daftar objek yang akan dihapus per akun sebelum user menekan "Apply now" (`POST /jobs/:id/retention-apply`).

`web/src/pages/Executions.tsx`: filter job dan status (select), tabel (job, trigger, `StatusBadge`, mulai, durasi `formatDuration`, error singkat), baris dapat diklik ke `/executions/:id`, paginasi "Load more" memakai `before=<id terakhir>`.

`web/src/pages/ExecutionDetail.tsx`:
```tsx
import { useParams } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ExecutionDetail, LogEntry, api } from "@/lib/api";
import { Button } from "@/components/ui/button";
import { StatusBadge } from "@/components/StatusBadge";
import { formatBytes, formatDuration } from "@/lib/format";

export default function ExecutionDetailPage() {
  const { id = "" } = useParams();
  const qc = useQueryClient();
  const detail = useQuery({
    queryKey: ["execution", id],
    queryFn: () => api.get<ExecutionDetail>(`/executions/${id}`),
    refetchInterval: (q) => (q.state.data && ["queued", "running"].includes(q.state.data.status) ? 3000 : false),
  });
  const logs = useQuery({
    queryKey: ["execution", id, "logs"],
    queryFn: () => api.get<LogEntry[]>(`/executions/${id}/logs`),
    refetchInterval: detail.data && ["queued", "running"].includes(detail.data.status) ? 3000 : false,
  });
  const refresh = () => qc.invalidateQueries({ queryKey: ["execution", id] });
  const cancel = useMutation({ mutationFn: () => api.post(`/executions/${id}/cancel`), onSuccess: refresh });
  const retry = useMutation({ mutationFn: () => api.post(`/executions/${id}/retry-upload`), onSuccess: refresh });

  const d = detail.data;
  if (!d) return <div className="text-sm text-slate-500">Loading…</div>;
  const active = d.status === "queued" || d.status === "running";
  const retryable = ["partial", "failed", "interrupted"].includes(d.status) && d.artifact?.staged;

  return (
    <div className="space-y-6">
      <div className="flex items-start justify-between">
        <div>
          <h1 className="text-xl font-semibold">{d.job_name}</h1>
          <div className="mt-1 flex items-center gap-2 text-sm text-slate-600">
            <StatusBadge status={d.status} />
            {d.stage && <span>stage: {d.stage}</span>}
            <span>{d.trigger_type}</span>
            <span>{formatDuration(d.started_at, d.finished_at)}</span>
          </div>
          {d.error_message && <p className="mt-2 text-sm text-red-600">{d.error_message}</p>}
        </div>
        <div className="flex gap-2">
          {active && <Button variant="outline" onClick={() => cancel.mutate()}>Cancel</Button>}
          {retryable && <Button onClick={() => retry.mutate()}>Retry upload</Button>}
        </div>
      </div>
      {(cancel.error || retry.error) && <p role="alert" className="text-sm text-red-600">{((cancel.error ?? retry.error) as Error).message}</p>}

      {d.artifact && (
        <div className="rounded-lg border bg-white p-4 text-sm">
          <div className="font-medium">{d.artifact.file_name}</div>
          <div className="text-slate-500">{formatBytes(d.artifact.size_bytes)} · sha256 {d.artifact.sha256.slice(0, 16)}…</div>
        </div>
      )}

      <div className="rounded-lg border bg-white">
        <div className="border-b p-3 text-sm font-medium">Destinations</div>
        {d.destinations.map((x) => (
          <div key={x.id} className="flex items-center justify-between gap-4 border-b p-3 last:border-0">
            <div>
              <div className="font-medium">{x.account_name} <span className="text-xs text-slate-500">{x.provider}</span></div>
              <div className="text-xs text-slate-500">{x.object_key}</div>
              {x.error_message && <div className="text-sm text-red-600">{x.error_message}</div>}
            </div>
            <div className="flex items-center gap-3 text-sm">
              <span className="text-slate-500">attempts {x.attempts}</span>
              {x.status === "uploading" && d.artifact && <span>{formatBytes(x.bytes_uploaded)} / {formatBytes(d.artifact.size_bytes)}</span>}
              <StatusBadge status={x.status} />
            </div>
          </div>
        ))}
      </div>

      <div className="rounded-lg border bg-slate-950 p-3 font-mono text-xs text-slate-100">
        {(logs.data ?? []).map((l) => (
          <div key={l.id} className={l.level === "error" ? "text-red-400" : l.level === "warn" ? "text-amber-300" : ""}>
            {new Date(l.ts).toLocaleTimeString()} [{l.stage || "-"}] {l.message}
          </div>
        ))}
      </div>
    </div>
  );
}
```

- [ ] **Step 5: Jalankan test, commit**

Run: `cd web && npm test && npm run build`
Expected: PASS dan build sukses.

```bash
git add web
git commit -m "feat(web): job list/wizard with per-job account selection and execution detail with live per-destination status"
```

---

### Task 6: Sajikan SPA dari binary Go (`go:embed`)

**Files:**
- Create: `web/embed.go`, `web/dist/.gitkeep`, `internal/api/spa.go`
- Modify: `internal/api/router.go`, `internal/app/app.go`, `.gitignore`
- Test: `internal/api/spa_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/api/spa_test.go`:
```go
package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func spaFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":      {Data: []byte("<html>app</html>")},
		"assets/app-1.js": {Data: []byte("console.log(1)")},
	}
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec
}

func TestSPAServesAssetsAndFallsBackToIndex(t *testing.T) {
	h := spaHandler(spaFS())
	if r := get(h, "/assets/app-1.js"); r.Code != 200 || r.Body.String() != "console.log(1)" {
		t.Fatalf("asset: %d %q", r.Code, r.Body.String())
	}
	if r := get(h, "/some/client/route"); r.Code != 200 || r.Body.String() != "<html>app</html>" {
		t.Fatalf("fallback: %d %q", r.Code, r.Body.String())
	}
	if r := get(h, "/"); r.Code != 200 || r.Body.String() != "<html>app</html>" {
		t.Fatalf("root: %d", r.Code)
	}
}

func TestSPACachePolicy(t *testing.T) {
	h := spaHandler(spaFS())
	if cc := get(h, "/assets/app-1.js").Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Fatalf("hashed asset cache = %q", cc)
	}
	if cc := get(h, "/").Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("index cache = %q", cc)
	}
}

func TestSPAMissingAssetIs404NotIndex(t *testing.T) {
	h := spaHandler(spaFS())
	if r := get(h, "/assets/missing.js"); r.Code != 404 {
		t.Fatalf("missing asset must be 404, got %d", r.Code)
	}
}

func TestAPIUnknownPathStaysJSON404(t *testing.T) {
	r := NewRouter(Deps{Auth: nil, Version: "x", SPA: spaHandler(spaFS())})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/nope", nil))
	body, _ := io.ReadAll(rec.Body)
	if rec.Code != 404 || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("api 404 must stay JSON: %d %s", rec.Code, body)
	}
}
```
(`NewRouter` dengan `Auth: nil` hanya aman bila rute auth tidak dipanggil; bila Plan 1 `NewRouter` mendereferensi `d.Auth` saat konstruksi, gunakan service nyata dari `dbtest` seperti test lain.)

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/api/ -run 'SPA|APIUnknown' -v`
Expected: FAIL (`undefined: spaHandler`)

- [ ] **Step 3: Implementasi**

`internal/api/spa.go`:
```go
package api

import (
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// spaHandler menyajikan aset statis; path lain tanpa ekstensi jatuh ke index.html (routing sisi klien).
// Aset yang diminta tetapi tidak ada (mis. /assets/x.js) dijawab 404, bukan index.html.
func spaHandler(files fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(files))
	index, _ := fs.ReadFile(files, "index.html")
	serveIndex := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(index)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if p == "" || p == "index.html" {
			serveIndex(w)
			return
		}
		if st, err := fs.Stat(files, p); err == nil && !st.IsDir() {
			if strings.HasPrefix(p, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "no-cache")
			}
			fileServer.ServeHTTP(w, r)
			return
		}
		if path.Ext(p) != "" {
			http.NotFound(w, r)
			return
		}
		serveIndex(w)
	})
}
```
Pada `Deps` tambahkan `SPA http.Handler`; di `NewRouter` ganti `r.NotFound(...)` dengan:
```go
	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		if d.SPA != nil && !strings.HasPrefix(req.URL.Path, "/api/") {
			d.SPA.ServeHTTP(w, req)
			return
		}
		writeError(w, req, http.StatusNotFound, "not_found", "resource not found")
	})
```
(import `strings`). `web/embed.go`:
```go
// Package web menyematkan hasil build frontend.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var distFS embed.FS

// Dist mengembalikan isi folder dist (root berisi index.html).
func Dist() (fs.FS, error) { return fs.Sub(distFS, "dist") }
```
Buat `web/dist/.gitkeep` agar `go:embed` selalu valid pada checkout bersih (build tanpa frontend menghasilkan SPA kosong → fallback `index` kosong; `scripts/build` selalu membangun frontend dulu). `.gitignore`: `web/node_modules/`, `web/dist/*`, `!web/dist/.gitkeep`. Di `app.go`:
```go
	dist, err := web.Dist()
	if err != nil {
		return err
	}
	// ... pada api.Deps:  SPA: spaHandler(dist) → dieksport lewat api.NewSPA(dist)
```
Karena `spaHandler` tidak terekspor, tambahkan `func NewSPA(files fs.FS) http.Handler { return spaHandler(files) }` pada `spa.go` dan pakai `api.NewSPA(dist)` di `app.go`.

- [ ] **Step 4: Jalankan test, commit**

Run: `gofmt -w internal web && go vet ./... && go test ./... -count=1`
Expected: PASS semua.

```bash
git add web/embed.go web/dist/.gitkeep internal .gitignore
git commit -m "feat: serve embedded SPA with client-routing fallback and cache policy"
```

---

### Task 7: Layanan (systemd, Windows service) dan skrip build

**Files:**
- Create: `deploy/vaultory.service`, `cmd/vaultory/service_windows.go`, `cmd/vaultory/service_other.go`, `scripts/build.sh`, `scripts/build.ps1`, `docs/deployment.md`
- Modify: `cmd/vaultory/main.go`

- [ ] **Step 1: Unit systemd**

`deploy/vaultory.service`:
```ini
[Unit]
Description=Vaultory backup service
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=vaultory
Group=vaultory
ExecStart=/usr/local/bin/vaultory --config /etc/vaultory/config.yaml
Environment=VAULTORY_MASTER_KEY_FILE=/etc/vaultory/master.key
Restart=on-failure
RestartSec=5
# graceful shutdown: beri waktu worker menandai eksekusi sebagai interrupted
TimeoutStopSec=30
KillSignal=SIGTERM
# hardening
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
ReadWritePaths=/var/lib/vaultory

[Install]
WantedBy=multi-user.target
```
Catatan: `VAULTORY_MASTER_KEY_FILE` hanya valid bila `secret.ResolveKey` (Plan 1) mendukung variabel tersebut; bila Plan 1 hanya mendukung `VAULTORY_MASTER_KEY` (env) atau `master.key` di data dir, gunakan `Environment=VAULTORY_DATA_DIR=/var/lib/vaultory` dan biarkan `master.key` dibuat di sana dengan izin 0600, lalu hapus baris `VAULTORY_MASTER_KEY_FILE`.

- [ ] **Step 2: Windows service wrapper**

`cmd/vaultory/service_other.go`:
```go
//go:build !windows

package main

import "context"

// runAsService selalu false di non-Windows; systemd menjalankan proses biasa.
func runAsService(run func(ctx context.Context) error) (bool, error) { return false, nil }
```
`cmd/vaultory/service_windows.go`:
```go
//go:build windows

package main

import (
	"context"

	"golang.org/x/sys/windows/svc"
)

type winService struct{ run func(ctx context.Context) error }

func (s *winService) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.run(ctx) }()
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case err := <-done:
			if err != nil {
				return false, 1
			}
			return false, 0
		case c := <-req:
			switch c.Cmd {
			case svc.Interrogate:
				status <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending, WaitHint: 30000}
				cancel()
				<-done
				return false, 0
			}
		}
	}
}

// runAsService menjalankan run di bawah Service Control Manager bila proses dimulai oleh SCM.
func runAsService(run func(ctx context.Context) error) (bool, error) {
	isSvc, err := svc.IsWindowsService()
	if err != nil || !isSvc {
		return false, err
	}
	return true, svc.Run("Vaultory", &winService{run: run})
}
```
Pada `cmd/vaultory/main.go` bungkus pemanggilan `app.Run` menjadi fungsi `run(ctx)`; bila `runAsService(run)` mengembalikan `true`, keluar setelahnya; selain itu jalankan dengan konteks yang dibatalkan oleh `signal.NotifyContext(SIGINT, SIGTERM)` seperti sebelumnya. Jalankan `go get golang.org/x/sys` dan `go mod tidy`. Verifikasi kompilasi kedua platform:

Run: `go vet ./... && GOOS=windows go build -o /dev/null ./cmd/vaultory && GOOS=linux go build -o /dev/null ./cmd/vaultory`
Expected: tanpa error.

- [ ] **Step 3: Skrip build**

`scripts/build.sh`:
```bash
#!/usr/bin/env bash
# Membangun frontend lalu binary Go untuk linux/windows (amd64, arm64) ke ./dist-release
set -euo pipefail
cd "$(dirname "$0")/.."
VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"

(cd web && npm ci && npm test && npm run build)

mkdir -p dist-release
for target in linux/amd64 linux/arm64 windows/amd64; do
  os="${target%/*}"; arch="${target#*/}"
  ext=""; [ "$os" = "windows" ] && ext=".exe"
  out="dist-release/vaultory-${os}-${arch}${ext}"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o "$out" ./cmd/vaultory
  echo "built $out"
done
```
`scripts/build.ps1`:
```powershell
$ErrorActionPreference = "Stop"
Set-Location (Join-Path $PSScriptRoot "..")
$version = if ($env:VERSION) { $env:VERSION } else { "dev" }
Push-Location web; npm ci; npm test; npm run build; Pop-Location
New-Item -ItemType Directory -Force dist-release | Out-Null
foreach ($t in @(@("linux","amd64"), @("linux","arm64"), @("windows","amd64"))) {
  $env:GOOS = $t[0]; $env:GOARCH = $t[1]; $env:CGO_ENABLED = "0"
  $ext = if ($t[0] -eq "windows") { ".exe" } else { "" }
  $out = "dist-release/vaultory-$($t[0])-$($t[1])$ext"
  go build -trimpath -ldflags "-s -w -X main.version=$version" -o $out ./cmd/vaultory
  Write-Host "built $out"
}
Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED
```
Pastikan `cmd/vaultory/main.go` mendeklarasikan `var version = "dev"` agar `-X main.version` bekerja (Plan 1 sudah meneruskan `version` ke `app.Run`).

- [ ] **Step 4: Dokumen deployment**

`docs/deployment.md` berisi: prasyarat tool dump (`pg_dump`, `mysqldump`/`mariadb-dump` harus ada di PATH atau `tool_dir`, versi klien ≥ versi server); membuat `master.key` (`head -c32 /dev/urandom | base64`, izin 0600) atau env `VAULTORY_MASTER_KEY`, dengan peringatan **kehilangan key = seluruh kredensial tersimpan tak terbaca, backup key secara terpisah**; instalasi Linux (`useradd`, salin binary + `config.yaml` + unit, `systemctl enable --now vaultory`); instalasi Windows (`sc.exe create Vaultory binPath= "C:\vaultory\vaultory.exe --config C:\vaultory\config.yaml" start= auto`, `sc.exe failure Vaultory reset= 86400 actions= restart/5000`); reverse proxy HTTPS (contoh Caddy: `vaultory.example.com { reverse_proxy 127.0.0.1:8080 }`, set `server.public_url`, header `X-Forwarded-Proto`); pengaturan Google Drive OAuth (redirect URI `<public_url>/api/v1/oauth/gdrive/callback`); lokasi data/staging dan cara backup database SQLite aplikasi itu sendiri.

- [ ] **Step 5: Verifikasi build rilis**

Run: `bash scripts/build.sh`
Expected: tiga binary di `dist-release/`; jalankan `dist-release/vaultory-linux-amd64 --version` (atau binary platform host) mencetak versi. Jalankan binary host, buka `http://127.0.0.1:8080/`, dan pastikan halaman Setup muncul.

- [ ] **Step 6: Commit**

```bash
git add deploy cmd scripts docs/deployment.md go.mod go.sum
git commit -m "feat: systemd unit, Windows service wrapper, release build scripts and deployment guide"
```

---

### Task 8: Verifikasi end-to-end manual (checklist penerimaan)

Tidak ada kode baru; ini gerbang akhir terhadap 12 kriteria penerimaan spec §15 pada build rilis. Jalankan dengan PostgreSQL dan MySQL/MariaDB lokal (Docker: `docker run -d -e POSTGRES_PASSWORD=pw -p 5432:5432 postgres:16`, `docker run -d -e MYSQL_ROOT_PASSWORD=pw -p 3306:3306 mysql:8`) dan dua folder lokal sebagai akun storage.

- [ ] **Step 1: Checklist**

1. Setup admin → login → logout → login ulang (cookie `HttpOnly`, aksi POST tanpa header CSRF ditolak 403).
2. Tambah koneksi PostgreSQL dan MySQL; "Test connection" menampilkan healthy + versi + latensi; hentikan container → "Check now" menjadi **Unhealthy** dengan pesan jelas dan dashboard ikut berubah (SSE tanpa refresh).
3. Tambah dua akun `local` (A dan B) — dan, bila tersedia, dua akun Google Drive/SFTP sejenis.
4. Job 1 (PostgreSQL → akun A saja) dan Job 2 (MySQL → akun B saja); jalankan keduanya; ZIP muncul **hanya** di akun yang dipilih, isi ZIP berisi `.dump` / `.sql` yang valid (`pg_restore -l` pada dump PostgreSQL).
5. Job dengan dua destinasi: buat salah satu destinasi gagal (folder read-only) → status `partial`; perbaiki → **Retry upload** → `succeeded` tanpa dump ulang (log memuat "resuming from staged artifact").
6. Job file/folder dengan pola exclude → ZIP hanya berisi file yang diharapkan.
7. Hentikan database lalu jalankan job database → eksekusi `failed` cepat dengan pesan "database health check failed" dan tanpa percobaan ulang dump.
8. Jadwal `@every 1m` pada satu job → eksekusi `schedule` muncul otomatis; job tidak tumpang-tindih bila run sebelumnya masih berjalan.
9. Retention keep_last=2 → setelah 4 run, preview menampilkan 2 objek lama; Apply menghapusnya dari akun terkait saja; objek terbaru per destinasi tidak pernah terhapus.
10. Matikan proses (kill -9) saat upload besar → start ulang: eksekusi di-requeue otomatis dan selesai dari artifact staging; bila mati saat dump → status `interrupted` dengan log penjelasan.
11. `Ctrl+C` saat job berjalan → shutdown rapi (eksekusi `interrupted`, proses keluar < 30 detik).
12. Periksa `data/vaultory.db`: kolom `password_enc`/`config_enc` berawalan `v1:`; log aplikasi dan UI tidak pernah memuat password/secret.

- [ ] **Step 2: Catat hasil**

Tulis hasil per butir (lulus/gagal + catatan) di `docs/acceptance-results.md`; perbaiki setiap kegagalan sebagai bug terpisah sebelum rilis. Commit:

```bash
git add docs/acceptance-results.md
git commit -m "docs: record backup acceptance test results"
```

---

## Self-Review (Plan 5)

- **Spec coverage §13 (frontend):** dashboard (hitungan, last/next run, ukuran, ringkasan health) → Task 3; koneksi database + health (status, latensi, pesan, check now, test sebelum simpan) → Task 3; akun storage multi-akun per provider + SFTP host key confirm + GDrive authorize → Task 4; wizard job dengan pemilihan akun per destinasi (akun GDrive ke-2 dapat dipilih terpisah dari ke-1, diuji), jadwal preset+timezone, retensi + preview → Task 5; eksekusi list/detail dengan status per-destinasi, log, cancel, retry upload (hanya bila artifact masih di staging) + pembaruan real-time (SSE → invalidate) → Task 2/5; SPA tertanam + fallback + cache policy → Task 6; layanan Linux/Windows + shutdown rapi + build rilis → Task 7; acceptance checklist 12 butir → Task 8. Restore sengaja tidak ada di UI.
- **Placeholder scan:** komponen form besar (`ConnectionForm`, `StorageAccountForm`, `Jobs`, `JobWizard`, `Executions`) dideskripsikan dengan kolom, validasi, endpoint, dan pesan yang tepat karena test perilakunya sudah menetapkan kontrak (label, tombol, payload); `Dashboard`, `Connections`, `StorageAccounts`, `ExecutionDetail`, util, dan semua file Go ditulis lengkap. Pelaksana harus menulis isi komponen yang dideskripsikan hingga test-nya hijau.
- **Konsistensi:** payload `buildPayload`/`jobs.Input`/`connections.Input` mengikuti JSON tag backend (`db_type`, `database_name`, `files_config`, `destinations[{account_id,remote_dir}]`, `schedule_cron`, `retention_keep_*`); event SSE (`execution.updated`, `destination.updated`, `health.changed`) identik dengan yang dipublikasikan runner/monitor di Plan 4b/4c; rute API identik dengan Plan 4c.
- **Risiko:** (1) Nama field respons `authorize` (`url`) dan `/auth/status` (`needs_setup`) harus dicocokkan dengan handler Plan 1/3 aktual. (2) shadcn CLI menghasilkan file di `web/src/components/ui`; versi CLI dapat mengubah path/alias — sesuaikan `components.json`. (3) `EventSource` tidak mengirim header kustom; rute `/events` adalah GET sehingga tidak membutuhkan CSRF, dan cookie sesi dikirim otomatis (same-origin). (4) Test `JobWizard` bergantung pada label aksesibel (`Job name`, `Database`, nama akun, `Schedule`, `Time`) — pertahankan persis.

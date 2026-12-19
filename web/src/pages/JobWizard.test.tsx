import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import JobWizard from "./JobWizard";
import { api, ApiError } from "@/lib/api";

const conns = [{ id: "c1", name: "prod-pg", db_type: "postgres" }];
const accs = [
  { id: "a1", name: "gdrive-1", provider: "gdrive" },
  { id: "a2", name: "gdrive-2", provider: "gdrive" },
];

afterEach(() => vi.restoreAllMocks());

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
  // field names and nullability of jobs.Input
  expect(body).toMatchObject({ zip_level: 6, allow_overlap: false, enabled: true, retention_keep_last: null, retention_keep_days: null });
  expect(body).not.toHaveProperty("files_config");
  expect(typeof body.timezone).toBe("string");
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

test("custom cron and timezone are validated client-side and sent as typed", async () => {
  const post = setup();
  await userEvent.type(await screen.findByLabelText(/job name/i), "Weekdays");
  await userEvent.selectOptions(screen.getByLabelText(/database/i), "c1");
  await userEvent.click(screen.getByLabelText(/gdrive-1/i));
  await userEvent.selectOptions(screen.getByLabelText(/schedule/i), "custom");
  await userEvent.type(screen.getByLabelText(/cron expression/i), "0 0 2 * * *");
  const zone = screen.getByLabelText(/^zone/i);
  await userEvent.clear(zone);
  await userEvent.type(zone, "Mars/Base");
  await userEvent.click(screen.getByRole("button", { name: /save job/i }));
  expect(await screen.findByText(/5 fields/i)).toBeInTheDocument();
  expect(screen.getByText(/unknown timezone/i)).toBeInTheDocument();
  expect(screen.getByLabelText(/cron expression/i)).toHaveAttribute("aria-invalid", "true");
  expect(post).not.toHaveBeenCalled();

  await userEvent.clear(screen.getByLabelText(/cron expression/i));
  await userEvent.type(screen.getByLabelText(/cron expression/i), "*/30 * * * 1-5");
  await userEvent.clear(zone);
  await userEvent.type(zone, "Asia/Jakarta");
  await userEvent.click(screen.getByRole("button", { name: /save job/i }));
  await waitFor(() => expect(post).toHaveBeenCalled());
  expect(post.mock.calls[0][1]).toMatchObject({ schedule_cron: "*/30 * * * 1-5", timezone: "Asia/Jakarta" });
});

test("files job sends files_config in the backend shape and requires absolute paths", async () => {
  const post = setup();
  await userEvent.type(await screen.findByLabelText(/job name/i), "Docs");
  await userEvent.selectOptions(screen.getByLabelText(/backup type/i), "files");
  await userEvent.type(screen.getByLabelText(/^paths/i), "relative/dir");
  await userEvent.click(screen.getByLabelText(/gdrive-1/i));
  await userEvent.click(screen.getByRole("button", { name: /save job/i }));
  expect(await screen.findByText(/must be absolute/i)).toBeInTheDocument();
  expect(post).not.toHaveBeenCalled();

  await userEvent.clear(screen.getByLabelText(/^paths/i));
  await userEvent.type(screen.getByLabelText(/^paths/i), "/srv/docs{enter}  {enter}C:\\Data");
  await userEvent.type(screen.getByLabelText(/exclude patterns/i), "*.tmp{enter}node_modules");
  await userEvent.type(screen.getByLabelText(/remote folder.*gdrive-1/i), "backups/docs");
  await userEvent.click(screen.getByRole("button", { name: /save job/i }));
  await waitFor(() => expect(post).toHaveBeenCalled());
  const body = post.mock.calls[0][1] as any;
  expect(body.job_type).toBe("files");
  expect(body).not.toHaveProperty("connection_id");
  expect(body.files_config).toEqual({
    paths: ["/srv/docs", "C:\\Data"],
    include: [],
    exclude: ["*.tmp", "node_modules"],
    include_hidden: true,
    symlinks: "skip",
    fail_on_read_error: false,
  });
  expect(body.destinations).toEqual([{ account_id: "a1", remote_dir: "backups/docs" }]);
});

test("rejects an absolute remote folder like the backend does", async () => {
  const post = setup();
  await userEvent.type(await screen.findByLabelText(/job name/i), "X");
  await userEvent.selectOptions(screen.getByLabelText(/database/i), "c1");
  await userEvent.click(screen.getByLabelText(/gdrive-1/i));
  await userEvent.type(screen.getByLabelText(/remote folder.*gdrive-1/i), "/abs");
  await userEvent.click(screen.getByRole("button", { name: /save job/i }));
  expect(await screen.findByText(/must be relative/i)).toBeInTheDocument();
  expect(post).not.toHaveBeenCalled();
});

test("shows backend validation errors (422) and does not double submit", async () => {
  vi.spyOn(api, "get").mockImplementation(async (p: string) => (p.startsWith("/connections") ? conns : accs) as any);
  let reject!: (e: unknown) => void;
  const post = vi.spyOn(api, "post").mockReturnValue(new Promise((_, r) => (reject = r)));
  render(<QueryClientProvider client={new QueryClient()}><MemoryRouter><JobWizard /></MemoryRouter></QueryClientProvider>);
  await userEvent.type(await screen.findByLabelText(/job name/i), "Dup");
  await userEvent.selectOptions(screen.getByLabelText(/database/i), "c1");
  await userEvent.click(screen.getByLabelText(/gdrive-1/i));
  await userEvent.click(screen.getByRole("button", { name: /save job/i }));
  await waitFor(() => expect(screen.getByRole("button", { name: /saving/i })).toBeDisabled());
  await userEvent.click(screen.getByRole("button", { name: /saving/i }));
  expect(post).toHaveBeenCalledTimes(1);
  reject(new ApiError(409, "name_taken", "name already in use"));
  expect(await screen.findByRole("alert")).toHaveTextContent(/name already in use/i);
});

test("empty states link to the connection and storage pages", async () => {
  vi.spyOn(api, "get").mockResolvedValue([]);
  render(<QueryClientProvider client={new QueryClient()}><MemoryRouter><JobWizard /></MemoryRouter></QueryClientProvider>);
  expect(await screen.findByRole("link", { name: /add a database connection/i })).toHaveAttribute("href", "/connections");
  expect(await screen.findByRole("link", { name: /add a storage account/i })).toHaveAttribute("href", "/storage");
});

// ---- edit mode ----
const job = {
  id: "j1", name: "Nightly PG", description: "", job_type: "database", connection_id: "c1", zip_level: 9,
  schedule_cron: "30 23 * * *", timezone: "UTC", allow_overlap: true, retention_keep_last: 3, retention_keep_days: null,
  enabled: false, destinations: [{ account_id: "a2", remote_dir: "pg" }], created_at: "", updated_at: "",
};
const candidates = [
  { destination_id: "d1", execution_id: "e1", account_id: "a2", account_name: "gdrive-2", object_key: "pg/old-1.zip", created_at: "2026-01-01T00:00:00Z" },
  { destination_id: "d2", execution_id: "e2", account_id: "a2", account_name: "gdrive-2", object_key: "pg/old-2.zip", created_at: "2026-01-02T00:00:00Z" },
];

function renderEdit(
  serverJob: typeof job = job,
  qc = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
) {
  vi.spyOn(api, "get").mockImplementation(async (p: string) => {
    if (p.startsWith("/connections")) return conns as any;
    if (p.startsWith("/storage-accounts")) return accs as any;
    if (p === "/jobs/j1/retention-preview") return candidates as any;
    if (p === "/jobs/j1") return serverJob as any;
    throw new Error(`unexpected GET ${p}`);
  });
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={["/jobs/j1"]}>
        <Routes>
          <Route path="/jobs/:id" element={<JobWizard />} />
          <Route path="/jobs" element={<div>jobs list</div>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

test("edit loads the job and PUTs the full input (PUT semantics)", async () => {
  renderEdit();
  const put = vi.spyOn(api, "put").mockResolvedValue(job);
  expect(await screen.findByDisplayValue("Nightly PG")).toBeInTheDocument();
  expect(screen.getByRole("checkbox", { name: /gdrive-2/i })).toBeChecked();
  expect(screen.getByLabelText(/^time$/i)).toHaveValue("23:30");
  await userEvent.click(screen.getByRole("button", { name: /save job/i }));
  await waitFor(() => expect(put).toHaveBeenCalled());
  const [path, body] = put.mock.calls[0] as [string, any];
  expect(path).toBe("/jobs/j1");
  expect(body).toEqual({
    name: "Nightly PG", description: "", job_type: "database", connection_id: "c1", zip_level: 9,
    schedule_cron: "30 23 * * *", timezone: "UTC", allow_overlap: true, retention_keep_last: 3, retention_keep_days: null,
    enabled: false, destinations: [{ account_id: "a2", remote_dir: "pg" }],
  });
  expect(await screen.findByText("jobs list")).toBeInTheDocument();
});

test("edit shows 'job not found' for a deleted job", async () => {
  vi.spyOn(api, "get").mockImplementation(async (p: string) => {
    if (p === "/jobs/j1") throw new ApiError(404, "not_found", "resource not found");
    return [] as any;
  });
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={["/jobs/j1"]}>
        <Routes><Route path="/jobs/:id" element={<JobWizard />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  expect(await screen.findByText(/job not found/i)).toBeInTheDocument();
});

test("retention apply requires a preview and an explicit confirmation stating the count", async () => {
  renderEdit();
  let resolve!: (v: unknown) => void;
  const post = vi.spyOn(api, "post").mockReturnValue(new Promise((r) => (resolve = r)));
  await screen.findByDisplayValue("Nightly PG");
  expect(screen.queryByRole("button", { name: /apply retention/i })).not.toBeInTheDocument();
  await userEvent.click(screen.getByRole("button", { name: /preview retention/i }));
  expect(await screen.findByText("pg/old-1.zip")).toBeInTheDocument();
  expect(screen.getByText("pg/old-2.zip")).toBeInTheDocument();
  expect(post).not.toHaveBeenCalled();

  await userEvent.click(screen.getByRole("button", { name: /apply retention/i }));
  const dialog = await screen.findByRole("dialog");
  expect(dialog).toHaveTextContent(/permanently delete 2 backup/i);
  expect(post).not.toHaveBeenCalled();
  await userEvent.click(within(dialog).getByRole("button", { name: /delete 2/i }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/jobs/j1/retention-apply"));
  await waitFor(() => expect(within(screen.getByRole("dialog")).getByRole("button", { name: /deleting/i })).toBeDisabled());
  resolve({ deleted: 1, errors: ["gdrive-2: pg/old-2.zip: quota"] });
  expect(await screen.findByText(/deleted 1 object/i)).toBeInTheDocument();
  expect(screen.getByText(/pg\/old-2.zip: quota/)).toBeInTheDocument();
  expect(post).toHaveBeenCalledTimes(1);
});

test("edit waits for a fresh job instead of seeding the form from a stale cache", async () => {
  // Cache still says enabled=true (e.g. loaded before the list toggle), the server already has enabled=false.
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 60_000 } } });
  qc.setQueryData(["jobs", "j1"], { ...job, enabled: true });
  renderEdit({ ...job, enabled: false }, qc);
  const put = vi.spyOn(api, "put").mockResolvedValue(job);
  await screen.findByDisplayValue("Nightly PG");
  expect(screen.getByRole("checkbox", { name: /enabled/i })).not.toBeChecked();
  await userEvent.click(screen.getByRole("button", { name: /save job/i }));
  await waitFor(() => expect(put).toHaveBeenCalled());
  expect((put.mock.calls[0][1] as any).enabled).toBe(false);
});

test("retention preview and apply are blocked while retention edits are unsaved", async () => {
  renderEdit();
  vi.spyOn(api, "post").mockResolvedValue({ deleted: 0, errors: [] });
  await screen.findByDisplayValue("Nightly PG");
  await userEvent.click(screen.getByRole("button", { name: /preview retention/i }));
  expect(await screen.findByText("pg/old-1.zip")).toBeInTheDocument();
  expect(screen.getByRole("button", { name: /apply retention/i })).toBeEnabled();

  const keepLast = screen.getByLabelText(/keep last/i);
  await userEvent.clear(keepLast);
  await userEvent.type(keepLast, "5");
  expect(screen.getByText(/unsaved retention changes/i)).toBeInTheDocument();
  expect(screen.getByRole("button", { name: /apply retention/i })).toBeDisabled();
  expect(screen.getByRole("button", { name: /preview retention/i })).toBeDisabled();

  // back to the saved value: unblocked again
  await userEvent.clear(keepLast);
  await userEvent.type(keepLast, "3");
  expect(screen.queryByText(/unsaved retention changes/i)).not.toBeInTheDocument();
  expect(screen.getByRole("button", { name: /apply retention/i })).toBeEnabled();
});

test("a failed background refetch after seeding keeps the user's typed edits", async () => {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderEdit(job, qc);
  const name = await screen.findByDisplayValue("Nightly PG");
  await userEvent.clear(name);
  await userEvent.type(name, "Renamed");
  vi.mocked(api.get).mockImplementation(async (p: string) => {
    if (p === "/jobs/j1") throw new ApiError(500, "internal", "boom");
    if (p.startsWith("/connections")) return conns as any;
    if (p.startsWith("/storage-accounts")) return accs as any;
    throw new Error(`unexpected GET ${p}`);
  });
  await qc.refetchQueries({ queryKey: ["jobs", "j1"] });
  expect(await screen.findByText(/could not refresh/i)).toBeInTheDocument();
  expect(screen.getByLabelText(/job name/i)).toHaveValue("Renamed");
  expect(screen.queryByText(/could not load the job/i)).not.toBeInTheDocument();
});

test("a failed mount refetch over a stale cache shows the error and never seeds the stale job", async () => {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 60_000 } } });
  qc.setQueryData(["jobs", "j1"], { ...job, enabled: true });
  let fail = true;
  vi.spyOn(api, "get").mockImplementation(async (p: string) => {
    if (p.startsWith("/connections")) return conns as any;
    if (p.startsWith("/storage-accounts")) return accs as any;
    if (p === "/jobs/j1") {
      if (fail) throw new ApiError(500, "internal", "boom");
      return { ...job, enabled: false } as any;
    }
    throw new Error(`unexpected GET ${p}`);
  });
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={["/jobs/j1"]}>
        <Routes><Route path="/jobs/:id" element={<JobWizard />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  expect(await screen.findByText(/could not load the job/i)).toBeInTheDocument();
  expect(screen.queryByDisplayValue("Nightly PG")).not.toBeInTheDocument();
  // a later successful fetch seeds the fresh job, not the stale cached copy
  fail = false;
  await qc.refetchQueries({ queryKey: ["jobs", "j1"] });
  await screen.findByDisplayValue("Nightly PG");
  expect(screen.getByRole("checkbox", { name: /enabled/i })).not.toBeChecked();
});

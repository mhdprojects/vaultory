import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import Jobs from "./Jobs";
import { api, ApiError } from "@/lib/api";

const job = {
  id: "j1", name: "Nightly PG", description: "", job_type: "database", connection_id: "c1", zip_level: 6,
  schedule_cron: "30 23 * * *", timezone: "Asia/Jakarta", allow_overlap: false, retention_keep_last: null,
  retention_keep_days: 7, enabled: true, destinations: [{ account_id: "a1", remote_dir: "" }, { account_id: "a2", remote_dir: "x" }],
  created_at: "", updated_at: "",
};

const accounts = [
  { id: "a1", name: "Local disk", provider: "local" },
  { id: "a2", name: "gdrive-1", provider: "gdrive" },
];

afterEach(() => vi.restoreAllMocks());

function renderPage() {
  vi.spyOn(api, "get").mockImplementation(async (p: string) => (p === "/jobs" ? [job] : p === "/storage-accounts" ? accounts : []) as any);
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })}>
      <MemoryRouter initialEntries={["/jobs"]}>
        <Routes>
          <Route path="/jobs" element={<Jobs />} />
          <Route path="/executions/:id" element={<div>execution page</div>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

test("lists jobs with a readable schedule and destination count", async () => {
  renderPage();
  const row = (await screen.findByText("Nightly PG")).closest("tr")!;
  expect(within(row).getByText(/daily at 23:30/i)).toBeInTheDocument();
  expect(within(row).getByText(/asia\/jakarta/i)).toBeInTheDocument();
  expect(await within(row).findByText("Local disk")).toBeInTheDocument();
  expect(within(row).getByText("gdrive-1")).toBeInTheDocument();
  expect(within(row).getByText("Google Drive")).toBeInTheDocument();
  expect(within(row).getByText("/ (root)")).toBeInTheDocument();
  expect(within(row).getByText("/x")).toBeInTheDocument();
  expect(within(row).getByText("Enabled")).toBeInTheDocument();
  expect(screen.getByRole("link", { name: /new job/i })).toHaveAttribute("href", "/jobs/new");
});

test("run now navigates to the new execution", async () => {
  renderPage();
  const post = vi.spyOn(api, "post").mockResolvedValue({ id: "e9", status: "queued" });
  await userEvent.click(await screen.findByRole("button", { name: /run nightly pg now/i }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/jobs/j1/run"));
  expect(await screen.findByText("execution page")).toBeInTheDocument();
});

test("run now explains an overlap conflict", async () => {
  renderPage();
  vi.spyOn(api, "post").mockRejectedValue(new ApiError(409, "overlap", "job already has a queued or running execution"));
  await userEvent.click(await screen.findByRole("button", { name: /run nightly pg now/i }));
  expect(await screen.findByRole("alert")).toHaveTextContent("Job already has a queued or running execution");
});

test("toggling enabled PUTs the full job input", async () => {
  renderPage();
  const put = vi.spyOn(api, "put").mockResolvedValue({ ...job, enabled: false });
  await userEvent.click(await screen.findByRole("button", { name: /enabled nightly pg/i }));
  await waitFor(() => expect(put).toHaveBeenCalled());
  expect(put.mock.calls[0]).toEqual([
    "/jobs/j1",
    {
      name: "Nightly PG", description: "", job_type: "database", connection_id: "c1", zip_level: 6,
      schedule_cron: "30 23 * * *", timezone: "Asia/Jakarta", allow_overlap: false, retention_keep_last: null,
      retention_keep_days: 7, enabled: false, destinations: job.destinations,
    },
  ]);
});

test("delete asks for confirmation and explains a busy job", async () => {
  renderPage();
  const del = vi.spyOn(api, "del").mockRejectedValue(new ApiError(409, "busy", "job has queued or running executions"));
  await userEvent.click(await screen.findByRole("button", { name: /delete nightly pg/i }));
  const dialog = await screen.findByRole("dialog");
  expect(del).not.toHaveBeenCalled();
  await userEvent.click(within(dialog).getByRole("button", { name: /^delete$/i }));
  await waitFor(() => expect(del).toHaveBeenCalledWith("/jobs/j1"));
  expect(await within(dialog).findByRole("alert")).toHaveTextContent(/queued or running/i);
});

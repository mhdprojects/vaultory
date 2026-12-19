import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import ExecutionDetailPage from "./ExecutionDetail";
import { api, ApiError } from "@/lib/api";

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

afterEach(() => vi.restoreAllMocks());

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
  expect(await screen.findByText(/upload to gdrive-2 failed/)).toBeInTheDocument();
  await userEvent.click(screen.getByRole("button", { name: /retry upload/i }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/executions/e1/retry-upload"));
});

test("running executions offer cancel (after confirmation) instead of retry", async () => {
  vi.spyOn(api, "get").mockImplementation(async (p: string) => (p.endsWith("/logs") ? [] : { ...detail, status: "running", stage: "uploading", finished_at: null, error_message: "" }) as any);
  const post = vi.spyOn(api, "post").mockResolvedValue({ cancel_requested: true, status: "running" });
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: /cancel/i }));
  const dialog = await screen.findByRole("dialog");
  expect(post).not.toHaveBeenCalled();
  await userEvent.click(within(dialog).getByRole("button", { name: /cancel execution/i }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/executions/e1/cancel"));
  // a running execution may still finish another way: report what the server said, not "cancelled"
  expect(await screen.findByRole("status")).toHaveTextContent(/cancellation requested/i);
  expect(screen.queryByRole("button", { name: /retry upload/i })).not.toBeInTheDocument();
});

test("retry upload is hidden when the staged artifact is gone", async () => {
  vi.spyOn(api, "get").mockImplementation(async (p: string) => (p.endsWith("/logs") ? [] : { ...detail, artifact: { ...detail.artifact, staged: false } }) as any);
  renderPage();
  await screen.findByText("gdrive-1");
  expect(screen.queryByRole("button", { name: /retry upload/i })).not.toBeInTheDocument();
});

test("shows upload progress for uploading destinations", async () => {
  const running = {
    ...detail, status: "running", stage: "uploading", finished_at: null, error_message: "",
    destinations: [{ ...detail.destinations[1], status: "uploading", bytes_uploaded: 1024, error_message: "" }],
  };
  vi.spyOn(api, "get").mockImplementation(async (p: string) => (p.endsWith("/logs") ? [] : running) as any);
  renderPage();
  const bar = await screen.findByRole("progressbar", { name: /gdrive-2/i });
  expect(bar).toHaveAttribute("aria-valuenow", "50");
  expect(screen.getByText(/1\.0 KB \/ 2\.0 KB/)).toBeInTheDocument();
});

test("log messages are rendered as text, never as HTML", async () => {
  vi.spyOn(api, "get").mockImplementation(async (p: string) =>
    (p.endsWith("/logs") ? [{ id: 1, ts: "2026-01-01T00:00:02Z", level: "info", stage: "", message: "<img src=x onerror=alert(1)>" }] : detail) as any,
  );
  const { container } = renderPage();
  expect(await screen.findByText(/<img src=x onerror=alert\(1\)>/)).toBeInTheDocument();
  expect(container.querySelector("img")).toBeNull();
});

test("retry upload conflicts are explained", async () => {
  vi.spyOn(api, "get").mockImplementation(async (p: string) => (p.endsWith("/logs") ? [] : detail) as any);
  vi.spyOn(api, "post").mockRejectedValue(new ApiError(409, "overlap", "job already has a queued or running execution"));
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: /retry upload/i }));
  expect(await screen.findByRole("alert")).toHaveTextContent(/already has a queued or running execution/i);
});

test("unknown execution shows not found", async () => {
  vi.spyOn(api, "get").mockRejectedValue(new ApiError(404, "not_found", "resource not found"));
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={["/executions/e1"]}>
        <Routes><Route path="/executions/:id" element={<ExecutionDetailPage />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  expect(await screen.findByText(/execution not found/i)).toBeInTheDocument();
});

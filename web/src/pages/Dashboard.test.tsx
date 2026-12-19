import { render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import Dashboard from "./Dashboard";
import { api, ApiError } from "@/lib/api";

afterEach(() => vi.restoreAllMocks());

function renderPage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <Dashboard />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

test("renders counts, tracked size and next run", async () => {
  const get = vi.spyOn(api, "get").mockResolvedValue({
    running: 1, queued: 2, succeeded: 40, partial: 1, failed: 3, last_backup_at: null,
    next_run: { at: "2099-01-01T00:00:00Z", job_name: "Nightly PG" }, tracked_bytes: 5 * 1024 ** 3,
    health: { healthy: 3, degraded: 1, unhealthy: 2, unknown: 0 },
  });
  renderPage();
  expect(await screen.findByText("Nightly PG")).toBeInTheDocument();
  expect(get).toHaveBeenCalledWith("/dashboard");
  expect(screen.getByText("5.0 GB")).toBeInTheDocument();
  expect(screen.getByTestId("stat-failed")).toHaveTextContent("3");
  expect(screen.getByTestId("health-unhealthy")).toHaveTextContent("2");
  expect(screen.getByText(/never/i)).toBeInTheDocument(); // no backup yet
});

test("shows 'No schedule' when there is no upcoming run", async () => {
  vi.spyOn(api, "get").mockResolvedValue({
    running: 0, queued: 0, succeeded: 0, partial: 0, failed: 0, last_backup_at: null,
    next_run: null, tracked_bytes: 0, health: { healthy: 0, degraded: 0, unhealthy: 0, unknown: 0 },
  });
  renderPage();
  expect(await screen.findByText(/no schedule/i)).toBeInTheDocument();
});

test("shows an error when the dashboard cannot be loaded", async () => {
  vi.spyOn(api, "get").mockRejectedValue(new ApiError(500, "internal", "boom"));
  renderPage();
  expect(await screen.findByRole("alert")).toHaveTextContent(/boom/);
});

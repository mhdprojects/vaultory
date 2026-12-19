import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import Executions, { PAGE_SIZE } from "./Executions";
import { api } from "@/lib/api";

function exec(i: number) {
  return {
    id: `e${i}`, job_id: "j1", job_name: "Nightly PG", trigger_type: "schedule", status: i === 0 ? "failed" : "succeeded",
    stage: "", attempt: 1, queued_at: "2026-01-01T00:00:00Z", started_at: "2026-01-01T00:00:00Z",
    finished_at: "2026-01-01T00:01:05Z", error_message: i === 0 ? "dump failed: exit 1" : "", files_count: 0, bytes_processed: 0,
  };
}

afterEach(() => vi.restoreAllMocks());

function renderPage(entry = "/executions") {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={[entry]}>
        <Routes>
          <Route path="/executions" element={<Executions />} />
          <Route path="/executions/:id" element={<div>detail page</div>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

test("lists executions, filters by status and pages with before=<last id>", async () => {
  const firstPage = Array.from({ length: PAGE_SIZE }, (_, i) => exec(i));
  const get = vi.spyOn(api, "get").mockImplementation(async (p: string) => {
    if (p === "/jobs") return [{ id: "j1", name: "Nightly PG" }] as any;
    if (p.includes("before=")) return [exec(999)] as any;
    return firstPage as any;
  });
  renderPage();
  expect(await screen.findByText("dump failed: exit 1")).toBeInTheDocument();
  expect(get).toHaveBeenCalledWith(`/executions?limit=${PAGE_SIZE}`);
  expect(screen.getAllByText("1m 5s").length).toBeGreaterThan(0);

  await userEvent.click(screen.getByRole("button", { name: /load more/i }));
  await waitFor(() => expect(get).toHaveBeenCalledWith(`/executions?limit=${PAGE_SIZE}&before=e${PAGE_SIZE - 1}`));
  await waitFor(() => expect(screen.queryByRole("button", { name: /load more/i })).not.toBeInTheDocument());

  await userEvent.selectOptions(screen.getByLabelText(/status/i), "failed");
  await waitFor(() => expect(get).toHaveBeenCalledWith(`/executions?status=failed&limit=${PAGE_SIZE}`));
});

test("job filter comes from the URL and rows link to the detail page", async () => {
  const get = vi.spyOn(api, "get").mockImplementation(async (p: string) =>
    (p === "/jobs" ? [{ id: "j1", name: "Nightly PG" }] : [exec(1)]) as any,
  );
  renderPage("/executions?job_id=j1");
  await waitFor(() => expect(get).toHaveBeenCalledWith(`/executions?job_id=j1&limit=${PAGE_SIZE}`));
  await userEvent.click(await screen.findByRole("link", { name: /nightly pg/i }));
  expect(await screen.findByText("detail page")).toBeInTheDocument();
});

test("shows a download link only for executions with a downloadable local destination", async () => {
  vi.spyOn(api, "get").mockImplementation(async (p: string) => {
    if (p === "/jobs") return [] as any;
    return [{ ...exec(1), download_dest_id: "d1" }, exec(2)] as any;
  });
  renderPage();
  const link = await screen.findByRole("link", { name: "Download" });
  expect(link).toHaveAttribute("href", "/api/v1/executions/e1/destinations/d1/download");
  expect(screen.getAllByRole("link", { name: "Download" })).toHaveLength(1);
});

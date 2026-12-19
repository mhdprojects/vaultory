import { act, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, useNavigate, type NavigateFunction } from "react-router-dom";
import App from "./App";
import { api } from "@/lib/api";

afterEach(() => vi.restoreAllMocks());

describe("App", () => {
  it("renders the sign-in page at /login", async () => {
    vi.spyOn(api, "get").mockResolvedValue({ setup_required: false });
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter initialEntries={["/login"]}>
          <App />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(await screen.findByRole("heading", { name: /sign in/i })).toBeInTheDocument();
  });

  it("routes the Google Drive OAuth callback target (#/storage-accounts) to the storage page", async () => {
    vi.spyOn(api, "get").mockImplementation(async (p: string) => (p === "/auth/me" ? { id: "u1", username: "admin" } : []));
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter initialEntries={["/storage-accounts"]}>
          <App />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(await screen.findByRole("heading", { name: /storage accounts/i })).toBeInTheDocument();
  });

  it("remounts the job wizard when moving from /jobs/new to /jobs/:id", async () => {
    const job = {
      id: "j1", name: "Nightly PG", description: "", job_type: "database", connection_id: "c1", zip_level: 6,
      schedule_cron: "", timezone: "UTC", allow_overlap: false, retention_keep_last: null, retention_keep_days: null,
      enabled: true, destinations: [{ account_id: "a1", remote_dir: "" }], created_at: "", updated_at: "",
    };
    vi.spyOn(api, "get").mockImplementation(async (p: string) => {
      if (p === "/auth/me") return { id: "u1", username: "admin" } as any;
      if (p === "/connections") return [{ id: "c1", name: "prod-pg", db_type: "postgres" }] as any;
      if (p === "/storage-accounts") return [{ id: "a1", name: "gdrive-1", provider: "gdrive" }] as any;
      if (p === "/jobs/j1") return job as any;
      return [] as any;
    });
    let navigate!: NavigateFunction;
    function GrabNavigate() {
      navigate = useNavigate();
      return null;
    }
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter initialEntries={["/jobs/new"]}>
          <App />
          <GrabNavigate />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(await screen.findByRole("heading", { name: /new job/i })).toBeInTheDocument();
    await screen.findByLabelText(/job name/i);
    act(() => navigate("/jobs/j1"));
    expect(await screen.findByDisplayValue("Nightly PG")).toBeInTheDocument();
  });
});

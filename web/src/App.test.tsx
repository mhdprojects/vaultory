import { render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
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
});

import { act, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import RequireAuth from "./RequireAuth";
import { api, ApiError } from "@/lib/api";

class NoopEventSource {
  addEventListener() {}
  close() {}
}

beforeEach(() => vi.stubGlobal("EventSource", NoopEventSource));
afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

function newClient() {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

function renderGuard(qc = newClient()) {
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={["/"]}>
        <Routes>
          <Route path="/login" element={<div>login page</div>} />
          <Route element={<RequireAuth />}>
            <Route path="/" element={<div>protected</div>} />
          </Route>
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return qc;
}

test("renders the protected route when the session is valid", async () => {
  const get = vi.spyOn(api, "get").mockResolvedValue({ id: "u1", username: "admin" });
  renderGuard();
  expect(await screen.findByText("protected")).toBeInTheDocument();
  expect(get).toHaveBeenCalledWith("/auth/me");
});

test("redirects to login when there is no session", async () => {
  vi.spyOn(api, "get").mockRejectedValue(new ApiError(401, "unauthorized", "authentication required"));
  renderGuard();
  expect(await screen.findByText("login page")).toBeInTheDocument();
});

test("redirects to login when any request later reports 401", async () => {
  vi.spyOn(api, "get").mockResolvedValue({ id: "u1", username: "admin" });
  const qc = renderGuard();
  await screen.findByText("protected");
  act(() => {
    window.dispatchEvent(new Event("vaultory:unauthorized"));
  });
  expect(await screen.findByText("login page")).toBeInTheDocument();
  // The stale session must not let the guard through on the next visit.
  expect(qc.getQueryData(["me"])).toBeUndefined();
});

test("a previously cached auth error is re-checked instead of bouncing to login", async () => {
  const qc = newClient();
  await qc
    .fetchQuery({ queryKey: ["me"], queryFn: () => Promise.reject(new ApiError(401, "unauthorized", "x")) })
    .catch(() => undefined);
  expect(qc.getQueryState(["me"])?.status).toBe("error");
  vi.spyOn(api, "get").mockResolvedValue({ id: "u1", username: "admin" });
  renderGuard(qc);
  expect(await screen.findByText("protected")).toBeInTheDocument();
  expect(screen.queryByText("login page")).not.toBeInTheDocument();
});

test("forces the change-password screen while the default password is in use", async () => {
  vi.spyOn(api, "get").mockResolvedValue({ id: "u1", username: "admin", must_change_password: true });
  renderGuard();
  expect(await screen.findByRole("heading", { name: "Change your password" })).toBeInTheDocument();
  expect(screen.queryByText("protected")).not.toBeInTheDocument();
});

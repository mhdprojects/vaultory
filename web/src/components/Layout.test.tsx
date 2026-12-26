import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import Layout from "./Layout";
import { api, ApiError } from "@/lib/api";

afterEach(() => vi.restoreAllMocks());

function renderLayout() {
  const qc = new QueryClient();
  qc.setQueryData(["me"], { id: "u1", username: "admin" });
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={["/"]}>
        <Routes>
          <Route path="/login" element={<div>login page</div>} />
          <Route element={<Layout />}>
            <Route path="/" element={<div>dashboard body</div>} />
          </Route>
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return qc;
}

test("renders navigation, the signed-in user and the page", () => {
  renderLayout();
  for (const name of ["Dashboard", "Jobs", "Executions", "Databases", "Storage", "Settings"]) {
    expect(screen.getByRole("link", { name })).toBeInTheDocument();
  }
  expect(screen.getByText("admin")).toBeInTheDocument();
  expect(screen.getByText("dashboard body")).toBeInTheDocument();
});

test("sign out calls the API, clears the cache and goes to login", async () => {
  const post = vi.spyOn(api, "post").mockResolvedValue({ ok: true });
  const qc = renderLayout();
  const btn = screen.getByRole("button", { name: /sign out/i });
  expect(btn).toHaveAttribute("type", "button");
  await userEvent.click(btn);
  expect(await screen.findByText("login page")).toBeInTheDocument();
  expect(post).toHaveBeenCalledWith("/auth/logout");
  expect(qc.getQueryData(["me"])).toBeUndefined();
});

test("sign out still leaves when the session is already gone", async () => {
  vi.spyOn(api, "post").mockRejectedValue(new ApiError(401, "unauthorized", "authentication required"));
  renderLayout();
  await userEvent.click(screen.getByRole("button", { name: /sign out/i }));
  expect(await screen.findByText("login page")).toBeInTheDocument();
});

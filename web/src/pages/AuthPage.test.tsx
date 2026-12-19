import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import AuthPage from "./AuthPage";
import { api, ApiError } from "@/lib/api";

afterEach(() => vi.restoreAllMocks());

function renderPage(qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })) {
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={["/login"]}>
        <Routes>
          <Route path="/login" element={<AuthPage />} />
          <Route path="/" element={<div>home page</div>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return qc;
}

// GET /auth/status -> {setup_required: boolean} (internal/api/handlers_auth.go)
test("shows setup form when no user exists and submits it", async () => {
  vi.spyOn(api, "get").mockResolvedValue({ setup_required: true });
  const post = vi.spyOn(api, "post").mockResolvedValue({ id: "u1", username: "admin" });
  const qc = renderPage();
  await screen.findByRole("button", { name: /create account/i });
  await userEvent.type(screen.getByLabelText(/username/i), "admin");
  await userEvent.type(screen.getByLabelText(/^password/i), "a-long-password");
  await userEvent.click(screen.getByRole("button", { name: /create account/i }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/auth/setup", { username: "admin", password: "a-long-password" }));
  // Setup already starts a session (the backend sets the cookie): no extra login call.
  expect(post).toHaveBeenCalledTimes(1);
  expect(await screen.findByText("home page")).toBeInTheDocument();
  expect(qc.getQueryData(["me"])).toEqual({ id: "u1", username: "admin" });
});

test("shows login form otherwise and surfaces server errors", async () => {
  vi.spyOn(api, "get").mockResolvedValue({ setup_required: false });
  vi.spyOn(api, "post").mockRejectedValue(new ApiError(401, "invalid_credentials", "invalid username or password"));
  renderPage();
  await userEvent.type(await screen.findByLabelText(/username/i), "admin");
  await userEvent.type(screen.getByLabelText(/^password/i), "wrong");
  await userEvent.click(screen.getByRole("button", { name: /sign in/i }));
  expect(await screen.findByRole("alert")).toHaveTextContent(/invalid username or password/i);
  expect(screen.getByLabelText(/^password/i)).toHaveValue("");
});

test("successful login caches the user and goes to the dashboard", async () => {
  vi.spyOn(api, "get").mockResolvedValue({ setup_required: false });
  const post = vi.spyOn(api, "post").mockResolvedValue({ id: "u1", username: "admin" });
  const qc = renderPage();
  await userEvent.type(await screen.findByLabelText(/username/i), "admin");
  await userEvent.type(screen.getByLabelText(/^password/i), "secret-password");
  await userEvent.click(screen.getByRole("button", { name: /sign in/i }));
  expect(await screen.findByText("home page")).toBeInTheDocument();
  expect(post).toHaveBeenCalledWith("/auth/login", { username: "admin", password: "secret-password" });
  expect(qc.getQueryData(["me"])).toEqual({ id: "u1", username: "admin" });
});

test("rejects short passwords on setup before calling the API", async () => {
  vi.spyOn(api, "get").mockResolvedValue({ setup_required: true });
  const post = vi.spyOn(api, "post").mockResolvedValue({});
  renderPage();
  await userEvent.type(await screen.findByLabelText(/username/i), "admin");
  await userEvent.type(screen.getByLabelText(/^password/i), "short");
  await userEvent.click(screen.getByRole("button", { name: /create account/i }));
  expect(await screen.findByText(/at least 10 characters/i)).toBeInTheDocument();
  expect(screen.getByLabelText(/^password/i)).toHaveAttribute("aria-invalid", "true");
  expect(post).not.toHaveBeenCalled();
});

test("rejects short usernames on setup before calling the API", async () => {
  vi.spyOn(api, "get").mockResolvedValue({ setup_required: true });
  const post = vi.spyOn(api, "post").mockResolvedValue({});
  renderPage();
  await userEvent.type(await screen.findByLabelText(/username/i), "ad");
  await userEvent.type(screen.getByLabelText(/^password/i), "a-long-password");
  await userEvent.click(screen.getByRole("button", { name: /create account/i }));
  expect(await screen.findByText(/3-64 characters/i)).toBeInTheDocument();
  expect(post).not.toHaveBeenCalled();
});

test("the submit button is typed", async () => {
  vi.spyOn(api, "get").mockResolvedValue({ setup_required: false });
  renderPage();
  expect(await screen.findByRole("button", { name: /sign in/i })).toHaveAttribute("type", "submit");
});

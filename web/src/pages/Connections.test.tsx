import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import Connections from "./Connections";
import { api, ApiError } from "@/lib/api";

const conn = {
  id: "c1", name: "prod-pg", db_type: "postgres", host: "db.local", port: 5432, username: "backup", password_set: true,
  password_unreadable: false, database_name: "appdb", tls_mode: "disable", tool_dir: "", health_enabled: true,
  health_interval_seconds: 300, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z",
  health: {
    id: "h1", connection_id: "c1", status: "unhealthy", latency_ms: 0, server_version: "", tool_version: "",
    message: "cannot connect: refused", checked_at: "2026-01-01T00:00:00Z",
  },
};

afterEach(() => vi.restoreAllMocks());

function renderPage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <Connections />
    </QueryClientProvider>,
  );
}

test("lists connections with health status and message", async () => {
  vi.spyOn(api, "get").mockResolvedValue([conn]);
  renderPage();
  expect(await screen.findByText("prod-pg")).toBeInTheDocument();
  expect(screen.getByText("Unhealthy")).toBeInTheDocument();
  expect(screen.getByText(/cannot connect: refused/)).toBeInTheDocument();
});

test("'Check now' triggers a health check", async () => {
  vi.spyOn(api, "get").mockResolvedValue([conn]);
  const post = vi.spyOn(api, "post").mockResolvedValue({ status: "healthy" });
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: /check now/i }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/connections/c1/health-check"));
});

test("'Check now' is disabled while running and shows backend errors", async () => {
  vi.spyOn(api, "get").mockResolvedValue([conn]);
  let reject!: (e: unknown) => void;
  const post = vi.spyOn(api, "post").mockReturnValue(new Promise((_, r) => (reject = r)));
  renderPage();
  const btn = await screen.findByRole("button", { name: /check now/i });
  await userEvent.click(btn);
  await waitFor(() => expect(screen.getByRole("button", { name: /checking/i })).toBeDisabled());
  await userEvent.click(screen.getByRole("button", { name: /checking/i }));
  expect(post).toHaveBeenCalledTimes(1);
  reject(new ApiError(409, "secrets_unreadable", "stored password cannot be decrypted; re-enter it"));
  expect(await screen.findByText(/stored password cannot be decrypted/)).toBeInTheDocument();
});

test("create form requires a password and tests credentials before saving", async () => {
  vi.spyOn(api, "get").mockResolvedValue([]);
  const post = vi.spyOn(api, "post").mockResolvedValue({ status: "healthy", message: "ok", latency_ms: 4 });
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: /add database/i }));
  await userEvent.type(screen.getByLabelText(/^name/i), "pg1");
  await userEvent.type(screen.getByLabelText(/host/i), "db.local");
  await userEvent.type(screen.getByLabelText(/username/i), "u");
  await userEvent.type(screen.getByLabelText(/database name/i), "d");
  await userEvent.click(screen.getByRole("button", { name: /test connection/i }));
  expect(await screen.findByText(/password is required/i)).toBeInTheDocument();
  expect(post).not.toHaveBeenCalled();
  const pw = screen.getByLabelText(/^password/i);
  expect(pw).toHaveAttribute("type", "password");
  expect(pw).toHaveAttribute("autocomplete", "new-password");
  await userEvent.type(pw, "pw");
  await userEvent.click(screen.getByRole("button", { name: /test connection/i }));
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith("/connections/test", expect.objectContaining({ host: "db.local", password: "pw" })),
  );
  expect(await screen.findByText(/healthy/i)).toBeInTheDocument();
});

test("create posts the backend payload shape and closes the dialog", async () => {
  vi.spyOn(api, "get").mockResolvedValue([]);
  const post = vi.spyOn(api, "post").mockResolvedValue({ ...conn, id: "c2", name: "my1" });
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: /add database/i }));
  const dialog = screen.getByRole("dialog");
  await userEvent.selectOptions(within(dialog).getByLabelText(/database type/i), "mysql");
  await userEvent.type(within(dialog).getByLabelText(/^name/i), "my1");
  await userEvent.type(within(dialog).getByLabelText(/host/i), "db.local");
  await userEvent.type(within(dialog).getByLabelText(/username/i), "root");
  await userEvent.type(within(dialog).getByLabelText(/^password/i), "secret");
  await userEvent.type(within(dialog).getByLabelText(/database name/i), "shop");
  await userEvent.click(within(dialog).getByRole("button", { name: /^save/i }));
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith("/connections", {
      name: "my1", db_type: "mysql", host: "db.local", port: 0, username: "root", password: "secret",
      database_name: "shop", tls_mode: "disable", tool_dir: "", health_enabled: true, health_interval_seconds: 300,
    }),
  );
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
});

test("validates port range and minimum health interval", async () => {
  vi.spyOn(api, "get").mockResolvedValue([]);
  const post = vi.spyOn(api, "post");
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: /add database/i }));
  await userEvent.type(screen.getByLabelText(/^port/i), "70000");
  const interval = screen.getByLabelText(/interval/i);
  await userEvent.clear(interval);
  await userEvent.type(interval, "10");
  await userEvent.click(screen.getByRole("button", { name: /^save/i }));
  expect(await screen.findByText(/port must be between 1 and 65535/i)).toBeInTheDocument();
  expect(screen.getByText(/at least 30/i)).toBeInTheDocument();
  expect(screen.getByLabelText(/^port/i)).toHaveAttribute("aria-invalid", "true");
  expect(post).not.toHaveBeenCalled();
});

test("edit with a blank password keeps the stored one (password omitted from PUT)", async () => {
  vi.spyOn(api, "get").mockResolvedValue([conn]);
  const put = vi.spyOn(api, "put").mockResolvedValue(conn);
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: /^edit/i }));
  const dialog = screen.getByRole("dialog");
  expect(within(dialog).getByLabelText(/^password/i)).toHaveValue("");
  const name = within(dialog).getByLabelText(/^name/i);
  await userEvent.clear(name);
  await userEvent.type(name, "prod-pg-2");
  await userEvent.click(within(dialog).getByRole("button", { name: /^save/i }));
  await waitFor(() => expect(put).toHaveBeenCalled());
  const [path, body] = put.mock.calls[0];
  expect(path).toBe("/connections/c1");
  expect(body).toMatchObject({ name: "prod-pg-2", host: "db.local", port: 5432, health_enabled: true });
  expect(body).not.toHaveProperty("password");
});

test("edit of a connection with an unreadable password requires re-entering it", async () => {
  vi.spyOn(api, "get").mockResolvedValue([{ ...conn, password_unreadable: true }]);
  const put = vi.spyOn(api, "put");
  renderPage();
  expect(await screen.findByText(/password cannot be decrypted/i)).toBeInTheDocument();
  await userEvent.click(screen.getByRole("button", { name: /^edit/i }));
  await userEvent.click(screen.getByRole("button", { name: /^save/i }));
  expect(await screen.findByText(/password is required/i)).toBeInTheDocument();
  expect(put).not.toHaveBeenCalled();
});

test("shows the backend error when saving fails", async () => {
  vi.spyOn(api, "get").mockResolvedValue([conn]);
  vi.spyOn(api, "put").mockRejectedValue(new ApiError(409, "name_taken", "name already in use"));
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: /^edit/i }));
  await userEvent.click(screen.getByRole("button", { name: /^save/i }));
  expect(await within(screen.getByRole("dialog")).findByRole("alert")).toHaveTextContent(/name already in use/);
  expect(screen.getByRole("dialog")).toBeInTheDocument();
});

test("delete asks for confirmation before deleting", async () => {
  vi.spyOn(api, "get").mockResolvedValue([conn]);
  const del = vi.spyOn(api, "del").mockResolvedValue({ deleted: true });
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: /^delete/i }));
  const dialog = screen.getByRole("dialog");
  expect(within(dialog).getByText(/prod-pg/)).toBeInTheDocument();
  expect(del).not.toHaveBeenCalled();
  await userEvent.click(within(dialog).getByRole("button", { name: /^delete/i }));
  await waitFor(() => expect(del).toHaveBeenCalledWith("/connections/c1"));
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
});

test("delete of a connection in use lists the jobs that use it", async () => {
  vi.spyOn(api, "get").mockResolvedValue([conn]);
  vi.spyOn(api, "del").mockRejectedValue(
    new ApiError(409, "in_use", "connection is used by: Nightly PG, Hourly", { jobs: ["Nightly PG", "Hourly"] }),
  );
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: /^delete/i }));
  const dialog = screen.getByRole("dialog");
  await userEvent.click(within(dialog).getByRole("button", { name: /^delete/i }));
  const alert = await within(dialog).findByRole("alert");
  expect(within(alert).getByText("Nightly PG")).toBeInTheDocument();
  expect(within(alert).getByText("Hourly")).toBeInTheDocument();
});

test("'Duplicate' asks only for name and database, and posts to the duplicate endpoint", async () => {
  vi.spyOn(api, "get").mockResolvedValue([conn]);
  const post = vi.spyOn(api, "post").mockResolvedValue({});
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: /duplicate prod-pg/i }));
  const dialog = await screen.findByRole("dialog");
  expect(within(dialog).queryByLabelText(/password/i)).not.toBeInTheDocument();
  const submit = within(dialog).getByRole("button", { name: /^duplicate$/i });
  expect(submit).toBeDisabled(); // database is required
  await userEvent.clear(within(dialog).getByLabelText("Name"));
  await userEvent.type(within(dialog).getByLabelText("Name"), "prod-pg-2");
  await userEvent.type(within(dialog).getByLabelText("Database name"), "otherdb");
  await userEvent.click(submit);
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith("/connections/c1/duplicate", { name: "prod-pg-2", database_name: "otherdb" }),
  );
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
});

test("'Duplicate' shows the backend error and stays open", async () => {
  vi.spyOn(api, "get").mockResolvedValue([conn]);
  vi.spyOn(api, "post").mockRejectedValue(new ApiError(409, "name_taken", "name already in use"));
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: /duplicate prod-pg/i }));
  const dialog = await screen.findByRole("dialog");
  await userEvent.type(within(dialog).getByLabelText("Database name"), "otherdb");
  await userEvent.click(within(dialog).getByRole("button", { name: /^duplicate$/i }));
  expect(await within(dialog).findByRole("alert")).toHaveTextContent(/name already in use/);
});

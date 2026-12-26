import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import StorageAccounts from "./StorageAccounts";
import { api, ApiError } from "@/lib/api";

const base = { created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z", secrets_unreadable: false, retention_days: 7 };
const accounts = [
  {
    ...base, id: "a1", name: "gdrive-1", provider: "gdrive", config: { client_id: "cid", folder_name: "Vaultory" },
    secrets_set: { client_secret: true, refresh_token: true }, last_test_ok: true, last_test_at: "2026-01-01T00:00:00Z", last_test_message: "OK",
  },
  {
    ...base, id: "a2", name: "gdrive-2", provider: "gdrive", config: { client_id: "cid2" }, secrets_set: { client_secret: true },
    last_test_ok: null, last_test_at: null, last_test_message: "",
  },
  {
    ...base, id: "a3", name: "nas", provider: "sftp",
    config: { host: "h", port: 22, username: "u", remote_dir: "/backups", auth: "password", host_key_fingerprint: "SHA256:old" },
    secrets_set: { password: true }, last_test_ok: false, last_test_at: "2026-01-01T00:00:00Z", last_test_message: "auth failed",
  },
];

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
});

function renderPage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <StorageAccounts />
    </QueryClientProvider>,
  );
}

test("shows multiple accounts of the same provider side by side", async () => {
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  renderPage();
  expect(await screen.findByText("gdrive-1")).toBeInTheDocument();
  expect(screen.getByText("gdrive-2")).toBeInTheDocument();
  expect(screen.getByText("nas")).toBeInTheDocument();
  expect(screen.getByText(/auth failed/)).toBeInTheDocument();
  expect(screen.getByText(/not authorized/i)).toBeInTheDocument();
});

test("Test button calls the per-account test endpoint", async () => {
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  const post = vi.spyOn(api, "post").mockResolvedValue({ ok: true, message: "OK" });
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: "Test nas" }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/storage-accounts/a3/test"));
});

test("a Google Drive account without a refresh token offers Authorize (full-page redirect)", async () => {
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  const post = vi.spyOn(api, "post").mockResolvedValue({ url: "https://accounts.google.com/o/oauth2/auth?x=1" });
  const assign = vi.fn();
  vi.stubGlobal("location", { ...window.location, assign });
  const open = vi.spyOn(window, "open");
  renderPage();
  const authorize = await screen.findByRole("button", { name: /authorize/i });
  await userEvent.click(authorize);
  await waitFor(() => expect(post).toHaveBeenCalledWith("/storage-accounts/a2/gdrive/authorize"));
  await waitFor(() => expect(assign).toHaveBeenCalledWith("https://accounts.google.com/o/oauth2/auth?x=1"));
  expect(open).not.toHaveBeenCalled();
});

test("shows the Google Drive callback outcome and cleans the query string", async () => {
  window.history.replaceState(null, "", "/?gdrive=error&message=google%20token%20exchange%20failed#/storage");
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  renderPage();
  expect(await screen.findByRole("alert")).toHaveTextContent(/google token exchange failed/);
  await waitFor(() => expect(window.location.search).toBe(""));
  expect(window.location.hash).toBe("#/storage");
});

test("shows success after Google Drive authorization", async () => {
  window.history.replaceState(null, "", "/?gdrive=ok#/storage");
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  renderPage();
  expect(await screen.findByText(/google drive authorized/i)).toBeInTheDocument();
});

test("SFTP: scanned host key must be explicitly trusted before saving", async () => {
  vi.spyOn(api, "get").mockResolvedValue([]);
  const post = vi.spyOn(api, "post").mockImplementation(async (path: string) => {
    if (path === "/storage-accounts/sftp-hostkey") return { fingerprint: "SHA256:abc" };
    return { ...accounts[2], id: "new" };
  });
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: /add account/i }));
  const dialog = screen.getByRole("dialog");
  await userEvent.selectOptions(within(dialog).getByLabelText(/^provider/i), "sftp");
  await userEvent.type(within(dialog).getByLabelText(/^name/i), "nas2");
  await userEvent.type(within(dialog).getByLabelText(/^host$/i), "sftp.local");
  await userEvent.type(within(dialog).getByLabelText(/^username/i), "bk");
  await userEvent.type(within(dialog).getByLabelText(/remote directory/i), "/data");
  const pw = within(dialog).getByLabelText(/^password/i);
  expect(pw).toHaveAttribute("type", "password");
  expect(pw).toHaveAttribute("autocomplete", "new-password");
  await userEvent.type(pw, "s3cret");

  await userEvent.click(within(dialog).getByRole("button", { name: /^save/i }));
  expect(await within(dialog).findByText(/trust the server's host key/i)).toBeInTheDocument();
  expect(post).not.toHaveBeenCalled();

  await userEvent.click(within(dialog).getByRole("button", { name: /scan host key/i }));
  await waitFor(() => expect(post).toHaveBeenCalledWith("/storage-accounts/sftp-hostkey", { host: "sftp.local", port: 22 }));
  expect(await within(dialog).findByText("SHA256:abc")).toBeInTheDocument();
  const fp = within(dialog).getByLabelText(/host key fingerprint/i);
  expect(fp).toHaveValue(""); // never auto-trusted
  await userEvent.click(within(dialog).getByRole("button", { name: /trust this key/i }));
  expect(fp).toHaveValue("SHA256:abc");

  await userEvent.click(within(dialog).getByRole("button", { name: /^save/i }));
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith("/storage-accounts", {
      name: "nas2", provider: "sftp",
      config: { host: "sftp.local", port: 22, username: "bk", remote_dir: "/data", auth: "password", host_key_fingerprint: "SHA256:abc" },
      secrets: { password: "s3cret" }, retention_days: 7,
    }),
  );
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
});

test("edit never pre-fills secrets and omits blank ones; provider is fixed", async () => {
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  const put = vi.spyOn(api, "put").mockResolvedValue(accounts[2]);
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: "Edit nas" }));
  const dialog = screen.getByRole("dialog");
  expect(within(dialog).getByLabelText(/^provider/i)).toBeDisabled();
  const pw = within(dialog).getByLabelText(/^password/i);
  expect(pw).toHaveValue("");
  expect(pw).toHaveAttribute("placeholder", expect.stringMatching(/unchanged/i));
  expect(within(dialog).getByLabelText(/host key fingerprint/i)).toHaveValue("SHA256:old");
  await userEvent.click(within(dialog).getByRole("button", { name: /^save/i }));
  await waitFor(() =>
    expect(put).toHaveBeenCalledWith("/storage-accounts/a3", {
      name: "nas", provider: "sftp",
      config: { host: "h", port: 22, username: "u", remote_dir: "/backups", auth: "password", host_key_fingerprint: "SHA256:old" },
      secrets: {}, retention_days: 7,
    }),
  );
});

test("lists each account's retention", async () => {
  vi.spyOn(api, "get").mockResolvedValue([accounts[0], { ...accounts[2], retention_days: 0 }, { ...accounts[1], retention_days: 1 }]);
  renderPage();
  expect(await screen.findByText("Backups older than 7 days are deleted automatically")).toBeInTheDocument();
  expect(screen.getByText("Backups older than 1 day are deleted automatically")).toBeInTheDocument();
  expect(screen.getByText("Backups are never deleted automatically")).toBeInTheDocument();
});

test("new account defaults to 7 days of retention and the value is editable per account", async () => {
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  const put = vi.spyOn(api, "put").mockResolvedValue(accounts[2]);
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: "Edit nas" }));
  const dialog = screen.getByRole("dialog");
  const days = within(dialog).getByLabelText(/keep backups for/i);
  expect(days).toHaveValue(7);
  await userEvent.clear(days);
  await userEvent.type(days, "30");
  await userEvent.click(within(dialog).getByRole("button", { name: /^save/i }));
  await waitFor(() => expect(put).toHaveBeenCalledWith("/storage-accounts/a3", expect.objectContaining({ retention_days: 30 })));
});

test("retention 0 is sent as 0 (never delete) and invalid values are rejected before saving", async () => {
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  const put = vi.spyOn(api, "put").mockResolvedValue(accounts[2]);
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: "Edit nas" }));
  const dialog = screen.getByRole("dialog");
  const days = within(dialog).getByLabelText(/keep backups for/i);
  for (const bad of ["", "-1", "2.5", "36501"]) {
    await userEvent.clear(days);
    if (bad) await userEvent.type(days, bad);
    await userEvent.click(within(dialog).getByRole("button", { name: /^save/i }));
    expect(await within(dialog).findByText(/whole number of days between 0 and 36500/i)).toBeInTheDocument();
  }
  expect(put).not.toHaveBeenCalled();
  await userEvent.clear(days);
  await userEvent.type(days, "0");
  await userEvent.click(within(dialog).getByRole("button", { name: /^save/i }));
  await waitFor(() => expect(put).toHaveBeenCalledWith("/storage-accounts/a3", expect.objectContaining({ retention_days: 0 })));
});

test("form Test sends the unsaved payload with account_id on edit and offers a presented host key", async () => {
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  const post = vi.spyOn(api, "post").mockResolvedValue({
    ok: false, message: "host key changed: server presented SHA256:new", host_key_fingerprint: "SHA256:new", host_key_mismatch: true,
  });
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: "Edit nas" }));
  const dialog = screen.getByRole("dialog");
  await userEvent.click(within(dialog).getByRole("button", { name: /test connection/i }));
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith("/storage-accounts/test", expect.objectContaining({ account_id: "a3", provider: "sftp", secrets: {} })),
  );
  expect(await within(dialog).findByText(/host key has changed/i)).toBeInTheDocument();
  expect(within(dialog).getByLabelText(/host key fingerprint/i)).toHaveValue("SHA256:old");
  await userEvent.click(within(dialog).getByRole("button", { name: /trust this key/i }));
  expect(within(dialog).getByLabelText(/host key fingerprint/i)).toHaveValue("SHA256:new");
});

test("delete of an account in use lists the jobs that use it", async () => {
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  const del = vi
    .spyOn(api, "del")
    .mockRejectedValue(new ApiError(409, "in_use", "storage account is used by: Nightly", { jobs: ["Nightly"] }));
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: "Delete nas" }));
  const dialog = screen.getByRole("dialog");
  expect(del).not.toHaveBeenCalled();
  await userEvent.click(within(dialog).getByRole("button", { name: /^delete/i }));
  await waitFor(() => expect(del).toHaveBeenCalledWith("/storage-accounts/a3"));
  const alert = await within(dialog).findByRole("alert");
  expect(within(alert).getByText("Nightly")).toBeInTheDocument();
});

test("an account with unreadable secrets requires re-entering them", async () => {
  vi.spyOn(api, "get").mockResolvedValue([{ ...accounts[2], secrets_unreadable: true, secrets_set: {} }]);
  const put = vi.spyOn(api, "put");
  renderPage();
  expect(await screen.findByText(/credentials cannot be decrypted/i)).toBeInTheDocument();
  await userEvent.click(screen.getByRole("button", { name: "Edit nas" }));
  await userEvent.click(screen.getByRole("button", { name: /^save/i }));
  expect(await screen.findByText(/password is required/i)).toBeInTheDocument();
  expect(put).not.toHaveBeenCalled();
});

test("Authorize refuses to redirect anywhere but https://accounts.google.com", async () => {
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  vi.spyOn(api, "post").mockResolvedValue({ url: "https://evil.example.com/o/oauth2/auth?x=1" });
  const assign = vi.fn();
  vi.stubGlobal("location", { ...window.location, assign });
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: /authorize/i }));
  expect(await screen.findByRole("alert")).toHaveTextContent(/unexpected authorization url/i);
  expect(assign).not.toHaveBeenCalled();
});

test("Authorize refuses a non-https Google URL", async () => {
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  vi.spyOn(api, "post").mockResolvedValue({ url: "http://accounts.google.com/o/oauth2/auth" });
  const assign = vi.fn();
  vi.stubGlobal("location", { ...window.location, assign });
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: /authorize/i }));
  expect(await screen.findByRole("alert")).toHaveTextContent(/unexpected authorization url/i);
  expect(assign).not.toHaveBeenCalled();
});

test("a crafted callback message is not echoed", async () => {
  window.history.replaceState(null, "", "/?gdrive=error&message=Call%20support%20at%20evil.example#/storage");
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  renderPage();
  const alert = await screen.findByRole("alert");
  expect(alert).toHaveTextContent(/google drive authorization failed/i);
  expect(alert).not.toHaveTextContent(/evil/);
});

test("gdrive=ok ignores any message parameter", async () => {
  window.history.replaceState(null, "", "/?gdrive=ok&message=visit%20evil.example#/storage");
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  renderPage();
  expect(await screen.findByText(/google drive authorized/i)).toBeInTheDocument();
  expect(screen.queryByText(/evil/)).not.toBeInTheDocument();
});

test("changing the host clears a trusted fingerprint so it must be re-trusted", async () => {
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  const put = vi.spyOn(api, "put");
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: "Edit nas" }));
  const dialog = screen.getByRole("dialog");
  const fp = within(dialog).getByLabelText(/host key fingerprint/i);
  expect(fp).toHaveValue("SHA256:old");
  await userEvent.type(within(dialog).getByLabelText(/^host$/i), "2");
  expect(fp).toHaveValue("");
  await userEvent.click(within(dialog).getByRole("button", { name: /^save/i }));
  expect(await within(dialog).findByText(/trust the server's host key/i)).toBeInTheDocument();
  expect(put).not.toHaveBeenCalled();
});

test("a scan that finishes after the host changed is not offered for trust", async () => {
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  let resolve!: (v: unknown) => void;
  vi.spyOn(api, "post").mockReturnValue(new Promise((r) => (resolve = r)));
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: "Edit nas" }));
  const dialog = screen.getByRole("dialog");
  await userEvent.click(within(dialog).getByRole("button", { name: /scan host key/i }));
  await userEvent.type(within(dialog).getByLabelText(/^host$/i), "2");
  resolve({ fingerprint: "SHA256:stale" });
  await new Promise((r) => setTimeout(r, 50));
  expect(within(dialog).queryByText("SHA256:stale")).not.toBeInTheDocument();
  expect(within(dialog).queryByRole("button", { name: /trust this key/i })).not.toBeInTheDocument();
});

test("a whitespace-only password is not sent on edit", async () => {
  vi.spyOn(api, "get").mockResolvedValue(accounts);
  const put = vi.spyOn(api, "put").mockResolvedValue(accounts[2]);
  renderPage();
  await userEvent.click(await screen.findByRole("button", { name: "Edit nas" }));
  const dialog = screen.getByRole("dialog");
  await userEvent.type(within(dialog).getByLabelText(/^password/i), "   ");
  await userEvent.click(within(dialog).getByRole("button", { name: /^save/i }));
  await waitFor(() => expect(put).toHaveBeenCalled());
  expect((put.mock.calls[0][1] as { secrets: unknown }).secrets).toEqual({});
});

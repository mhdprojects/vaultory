import { api, ApiError, qs } from "./api";

function mockFetch(status: number, body: unknown) {
  const f = vi.fn().mockResolvedValue({
    ok: status >= 200 && status < 300,
    status,
    json: async () => body,
  });
  vi.stubGlobal("fetch", f);
  return f;
}

afterEach(() => vi.unstubAllGlobals());

test("unwraps data and sends CSRF header + credentials", async () => {
  const f = mockFetch(200, { data: { hello: "world" }, error: null });
  const out = await api.get<{ hello: string }>("/health");
  expect(out.hello).toBe("world");
  const [url, init] = f.mock.calls[0];
  expect(url).toBe("/api/v1/health");
  expect(init.headers["X-Vaultory-CSRF"]).toBe("1");
  expect(init.credentials).toBe("same-origin");
});

test("POST sends JSON body", async () => {
  const f = mockFetch(200, { data: {} });
  await api.post("/jobs", { name: "x" });
  const init = f.mock.calls[0][1];
  expect(init.method).toBe("POST");
  expect(init.body).toBe(JSON.stringify({ name: "x" }));
  expect(init.headers["Content-Type"]).toBe("application/json");
});

test("throws ApiError with code, message and details", async () => {
  mockFetch(409, { data: null, error: { code: "in_use", message: "used", details: { jobs: ["A"] } } });
  await expect(api.del("/connections/1")).rejects.toMatchObject({
    status: 409,
    code: "in_use",
    message: "used",
    details: { jobs: ["A"] },
  });
});

test("401 raises an event so the app can redirect to login", async () => {
  mockFetch(401, { data: null, error: { code: "unauthorized", message: "no" } });
  const spy = vi.fn();
  window.addEventListener("vaultory:unauthorized", spy);
  await expect(api.get("/jobs")).rejects.toBeInstanceOf(ApiError);
  expect(spy).toHaveBeenCalled();
  window.removeEventListener("vaultory:unauthorized", spy);
});

test.each(["/auth/login", "/auth/setup"])("401 from %s does not raise the unauthorized event", async (path) => {
  mockFetch(401, { data: null, error: { code: "invalid_credentials", message: "invalid username or password" } });
  const spy = vi.fn();
  window.addEventListener("vaultory:unauthorized", spy);
  await expect(api.post(path, { username: "a", password: "b" })).rejects.toMatchObject({
    status: 401,
    code: "invalid_credentials",
  });
  expect(spy).not.toHaveBeenCalled();
  window.removeEventListener("vaultory:unauthorized", spy);
});

describe("qs", () => {
  test("builds an encoded query string, skipping empty values", () => {
    expect(qs({ before: "2026-01-01T00:00:00Z", limit: 50, status: undefined, job_id: null, q: "" })).toBe(
      "?before=2026-01-01T00%3A00%3A00Z&limit=50",
    );
  });
  test("returns an empty string when nothing is set", () => {
    expect(qs({ a: undefined, b: null, c: "" })).toBe("");
    expect(qs({})).toBe("");
  });
  test("keeps zero and false", () => {
    expect(qs({ limit: 0, enabled: false })).toBe("?limit=0&enabled=false");
  });
  test("encodes special characters", () => {
    expect(qs({ "job id": "a&b=c" })).toBe("?job+id=a%26b%3Dc");
  });
});

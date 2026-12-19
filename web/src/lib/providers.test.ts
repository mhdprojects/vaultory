import { PROVIDERS, buildPayload, defaultValues, validateAccount, visibleFields } from "./providers";

const ALL = ["local", "sftp", "ftp", "s3", "r2", "gdrive"] as const;

test("every provider declares fields and a label", () => {
  for (const key of ALL) {
    expect(PROVIDERS[key].label).toBeTruthy();
    expect(PROVIDERS[key].fields.length).toBeGreaterThan(0);
  }
});

test("buildPayload splits config and secrets and converts numbers (sftp, password auth)", () => {
  const p = buildPayload("sftp", {
    name: " nas ", host: "h", port: "2222", username: "u", remote_dir: "/b", auth: "password",
    host_key_fingerprint: "SHA256:x", password: "pw", private_key: "hidden for password auth", foo: "unknown",
  });
  expect(p.name).toBe("nas");
  expect(p.provider).toBe("sftp");
  // Keys mirror internal/storage/sftp.Config json tags; unknown keys are never sent (backend decodes strictly).
  expect(p.config).toEqual({ host: "h", port: 2222, username: "u", remote_dir: "/b", auth: "password", host_key_fingerprint: "SHA256:x" });
  expect(p.secrets).toEqual({ password: "pw" });
});

test("sftp key auth sends the private key and passphrase, not the password", () => {
  const p = buildPayload("sftp", {
    name: "k", host: "h", port: "22", username: "u", remote_dir: "/", auth: "key", host_key_fingerprint: "SHA256:x",
    password: "pw", private_key: "-----BEGIN-----", passphrase: "pp",
  });
  expect(p.secrets).toEqual({ private_key: "-----BEGIN-----", passphrase: "pp" });
});

test("empty secret values are omitted so existing secrets are kept on update", () => {
  const p = buildPayload("s3", { name: "b", bucket: "bk", region: "us-east-1", access_key: "AK", secret_key: "" });
  expect(p.secrets).toEqual({ access_key: "AK" });
  expect(p.config).toEqual({ bucket: "bk", region: "us-east-1", path_style: false });
});

test("ftp sends tls_mode and only sends skip-verify when TLS is on", () => {
  expect(buildPayload("ftp", { ...defaultValues("ftp"), host: "h", username: "u", remote_dir: "/", tls_insecure_skip_verify: true }).config)
    .toEqual({ host: "h", port: 21, username: "u", remote_dir: "/", tls_mode: "explicit", tls_insecure_skip_verify: true });
  expect(
    buildPayload("ftp", { ...defaultValues("ftp"), host: "h", username: "u", remote_dir: "/", tls_mode: "none", tls_insecure_skip_verify: true })
      .config,
  ).toEqual({ host: "h", port: 21, username: "u", remote_dir: "/", tls_mode: "none" });
});

test("visibleFields hides auth-specific sftp secrets", () => {
  const keys = (auth: string) => visibleFields("sftp", { auth }).map((f) => f.key);
  expect(keys("password")).toContain("password");
  expect(keys("password")).not.toContain("private_key");
  expect(keys("key")).toEqual(expect.arrayContaining(["private_key", "passphrase"]));
  expect(keys("key")).not.toContain("password");
});

test("validateAccount mirrors backend rules", () => {
  const sftp = validateAccount("sftp", { ...defaultValues("sftp"), name: "", host: "h", username: "u", port: "70000", remote_dir: "rel" }, {
    secretsSet: {},
  });
  expect(sftp.name).toMatch(/required/i);
  expect(sftp.port).toMatch(/between 1 and 65535/);
  expect(sftp.remote_dir).toMatch(/absolute/);
  expect(sftp.host_key_fingerprint).toMatch(/host key/i);
  expect(sftp.password).toMatch(/required/i);

  // On edit, a stored secret may be left blank.
  const edit = validateAccount("s3", { name: "b", bucket: "bk", region: "eu", access_key: "", secret_key: "" }, {
    secretsSet: { access_key: true, secret_key: true },
  });
  expect(edit).toEqual({});

  // Region may be omitted when a custom endpoint is set; the endpoint must be an http(s) URL.
  expect(validateAccount("s3", { name: "m", bucket: "bk", endpoint: "minio:9000", access_key: "a", secret_key: "s" }, { secretsSet: {} }))
    .toEqual({ endpoint: expect.stringMatching(/http/) });
  expect(validateAccount("s3", { name: "m", bucket: "bk", endpoint: "http://minio:9000", access_key: "a", secret_key: "s" }, { secretsSet: {} }))
    .toEqual({});

  expect(validateAccount("r2", { name: "r", account_id: "abc-1", bucket: "b", access_key: "a", secret_key: "s" }, { secretsSet: {} }).account_id)
    .toMatch(/alphanumeric/);
  expect(validateAccount("local", { name: "l", base_path: "backups" }, { secretsSet: {} }).base_path).toMatch(/absolute/);
  expect(validateAccount("local", { name: "l", base_path: "D:\\backups" }, { secretsSet: {} })).toEqual({});
  expect(validateAccount("gdrive", { name: "g", client_id: "id", client_secret: "s", folder_name: "a/b" }, { secretsSet: {} }).folder_name)
    .toMatch(/slash/);
});

test("whitespace-only secrets count as blank", () => {
  const p = buildPayload("ftp", { ...defaultValues("ftp"), name: "f", host: "h", username: "u", remote_dir: "/", password: "   " });
  expect(p.secrets).toEqual({});
  const errs = validateAccount("ftp", { ...defaultValues("ftp"), name: "f", host: "h", username: "u", remote_dir: "/", password: "  " }, {
    secretsSet: {},
  });
  expect(errs.password).toMatch(/required/i);
  // A non-blank secret is sent verbatim (no trimming of real values).
  expect(buildPayload("ftp", { ...defaultValues("ftp"), password: " pw " }).secrets).toEqual({ password: " pw " });
});

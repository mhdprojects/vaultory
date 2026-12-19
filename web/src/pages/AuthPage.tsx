import { useState, type FormEvent } from "react";
import { useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, ApiError, AUTH_LIMITS, type AuthStatus, type User } from "@/lib/api";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

type Field = "username" | "password";

function validateSetup(username: string, password: string): { field: Field; message: string } | null {
  const u = username.trim().length;
  if (u < AUTH_LIMITS.minUsername || u > AUTH_LIMITS.maxUsername) {
    return {
      field: "username",
      message: `Username must be ${AUTH_LIMITS.minUsername}-${AUTH_LIMITS.maxUsername} characters`,
    };
  }
  if (password.length < AUTH_LIMITS.minPassword) {
    return { field: "password", message: `Password must be at least ${AUTH_LIMITS.minPassword} characters` };
  }
  return null;
}

export default function AuthPage() {
  const nav = useNavigate();
  const qc = useQueryClient();
  const status = useQuery({ queryKey: ["auth-status"], queryFn: () => api.get<AuthStatus>("/auth/status") });
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [error, setError] = useState("");
  const [errorField, setErrorField] = useState<Field | null>(null);
  const [busy, setBusy] = useState(false);

  if (status.isPending) {
    return (
      <div role="status" className="p-8 text-sm text-slate-500">
        Loading…
      </div>
    );
  }
  const setup = status.data?.setup_required ?? false;

  async function submit(e: FormEvent) {
    e.preventDefault();
    setError("");
    setErrorField(null);
    const name = username.trim();
    if (setup) {
      const invalid = validateSetup(name, password);
      if (invalid) {
        setError(invalid.message);
        setErrorField(invalid.field);
        return;
      }
    }
    setBusy(true);
    try {
      // Both endpoints start the session (HttpOnly cookie) and return the user.
      const user = await api.post<User>(setup ? "/auth/setup" : "/auth/login", { username: name, password });
      qc.setQueryData(["me"], user);
      qc.removeQueries({ queryKey: ["auth-status"] });
      nav("/", { replace: true });
    } catch (err) {
      // Someone else finished setup meanwhile: switch to the sign-in form.
      if (err instanceof ApiError && err.code === "setup_done") void qc.invalidateQueries({ queryKey: ["auth-status"] });
      setError(err instanceof Error && err.message ? err.message : "Something went wrong");
      setPassword("");
      setBusy(false);
    }
  }

  const title = setup ? "Create admin account" : "Sign in";
  const errorId = "auth-error";
  return (
    <div className="flex min-h-screen items-center justify-center bg-slate-50">
      <form
        onSubmit={submit}
        noValidate
        aria-labelledby="auth-title"
        className="w-80 space-y-4 rounded-lg border bg-white p-6 shadow-sm"
      >
        <h1 id="auth-title" className="text-xl font-semibold">
          {title}
        </h1>
        {status.isError && (
          <p className="text-sm text-amber-700">Could not reach the server. You can still try to sign in.</p>
        )}
        <div className="space-y-1">
          <Label htmlFor="username">Username</Label>
          <Input
            id="username"
            name="username"
            value={username}
            onChange={(e) => setUsername(e.target.value)}
            autoComplete="username"
            required
            aria-invalid={errorField === "username" || undefined}
            aria-describedby={errorField === "username" ? errorId : undefined}
          />
        </div>
        <div className="space-y-1">
          <Label htmlFor="password">Password</Label>
          <Input
            id="password"
            name="password"
            type="password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            autoComplete={setup ? "new-password" : "current-password"}
            required
            aria-invalid={errorField === "password" || undefined}
            aria-describedby={errorField === "password" ? errorId : undefined}
          />
          {setup && (
            <p className="text-xs text-slate-500">Minimum {AUTH_LIMITS.minPassword} characters.</p>
          )}
        </div>
        {error && (
          <p id={errorId} role="alert" className="text-sm text-red-600">
            {error}
          </p>
        )}
        <Button type="submit" className="w-full" disabled={busy}>
          {setup ? "Create account" : "Sign in"}
        </Button>
      </form>
    </div>
  );
}

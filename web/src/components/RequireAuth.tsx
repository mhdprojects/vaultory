import { useEffect } from "react";
import { Navigate, Outlet, useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type User } from "@/lib/api";
import { useEventStream } from "@/lib/events";
import ChangePasswordForm from "@/components/ChangePasswordForm";
import { Button } from "@/components/ui/button";

export const ME_KEY = ["me"] as const;

export function useMe() {
  return useQuery({ queryKey: ME_KEY, queryFn: () => api.get<User>("/auth/me"), retry: false });
}

/**
 * Guards the authenticated part of the app. Only mounted on protected routes, so the
 * `vaultory:unauthorized` listener is never active on the login page (no redirect loop); api.ts also
 * does not broadcast 401s from /auth/login and /auth/setup.
 */
export default function RequireAuth() {
  const nav = useNavigate();
  const qc = useQueryClient();
  const me = useMe();
  useEventStream(me.isSuccess);

  useEffect(() => {
    const onUnauthorized = () => {
      // Drop the cached session so the guard re-checks after the next login instead of trusting it.
      qc.removeQueries({ queryKey: ME_KEY });
      nav("/login", { replace: true });
    };
    window.addEventListener("vaultory:unauthorized", onUnauthorized);
    return () => window.removeEventListener("vaultory:unauthorized", onUnauthorized);
  }, [nav, qc]);

  async function signOut() {
    try {
      await api.post("/auth/logout");
    } catch {
      // Session already gone: leaving is still the right outcome.
    }
    qc.clear();
    nav("/login", { replace: true });
  }

  // A cached error from an earlier visit is being re-checked: wait instead of bouncing to /login.
  if (me.isPending || (me.isError && me.isFetching)) {
    return (
      <div role="status" className="p-8 text-sm text-slate-500">
        Loading…
      </div>
    );
  }
  if (me.isError) return <Navigate to="/login" replace />;
  // Password never changed from the default: nothing else is usable until it is (the API enforces it too).
  if (me.data?.must_change_password) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-slate-50">
        <div className="w-96 space-y-4 rounded-lg border bg-white p-6 shadow-sm">
          <h1 className="text-xl font-semibold">Change your password</h1>
          <p className="text-sm text-slate-600">
            You are using the default password. Choose a new one to continue.
          </p>
          <ChangePasswordForm />
          <Button type="button" variant="ghost" size="sm" className="w-full" onClick={signOut}>
            Sign out
          </Button>
        </div>
      </div>
    );
  }
  return <Outlet />;
}

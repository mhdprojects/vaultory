import { useEffect } from "react";
import { Navigate, Outlet, useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type User } from "@/lib/api";
import { useEventStream } from "@/lib/events";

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

  // A cached error from an earlier visit is being re-checked: wait instead of bouncing to /login.
  if (me.isPending || (me.isError && me.isFetching)) {
    return (
      <div role="status" className="p-8 text-sm text-slate-500">
        Loading…
      </div>
    );
  }
  if (me.isError) return <Navigate to="/login" replace />;
  return <Outlet />;
}

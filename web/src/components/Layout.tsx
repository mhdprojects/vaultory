import { NavLink, Outlet, useNavigate } from "react-router-dom";
import { useQueryClient } from "@tanstack/react-query";
import { api, type User } from "@/lib/api";
import { useState } from "react";
import { Button } from "@/components/ui/button";
import ChangePasswordForm from "@/components/ChangePasswordForm";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";

const nav = [
  ["/", "Dashboard"],
  ["/jobs", "Jobs"],
  ["/executions", "Executions"],
  ["/connections", "Databases"],
  ["/storage", "Storage"],
  ["/settings", "Settings"],
] as const;

export default function Layout() {
  const navigate = useNavigate();
  const qc = useQueryClient();
  const me = qc.getQueryData<User>(["me"]);
  const [pwOpen, setPwOpen] = useState(false);

  async function logout() {
    try {
      await api.post("/auth/logout");
    } catch {
      // Session already gone or server unreachable: leaving the app is still the right outcome.
    }
    qc.clear();
    navigate("/login", { replace: true });
  }

  return (
    <div className="flex min-h-screen">
      <aside className="flex w-56 flex-col border-r bg-slate-50 p-4">
        <div className="mb-6 text-lg font-semibold">Vaultory</div>
        <nav aria-label="Main" className="flex flex-col gap-1">
          {nav.map(([to, label]) => (
            <NavLink
              key={to}
              to={to}
              end={to === "/"}
              className={({ isActive }) =>
                `rounded px-3 py-2 text-sm ${isActive ? "bg-slate-200 font-medium" : "hover:bg-slate-100"}`
              }
            >
              {label}
            </NavLink>
          ))}
        </nav>
        <div className="mt-8 space-y-2">
          {me?.username && <div className="px-3 text-xs text-slate-500">{me.username}</div>}
          <Button type="button" variant="ghost" size="sm" onClick={() => setPwOpen(true)}>
            Change password
          </Button>
          <Button type="button" variant="ghost" size="sm" onClick={logout}>
            Sign out
          </Button>
        </div>
      </aside>
      <main className="flex-1 p-6">
        <Outlet />
      </main>
      <Dialog open={pwOpen} onOpenChange={setPwOpen}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Change password</DialogTitle>
            <DialogDescription>Other signed-in sessions will be signed out.</DialogDescription>
          </DialogHeader>
          <ChangePasswordForm
            onDone={() => {
              setPwOpen(false);
            }}
          />
        </DialogContent>
      </Dialog>
    </div>
  );
}

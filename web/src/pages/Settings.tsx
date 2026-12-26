import { useEffect, useState, type FormEvent } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type AppSettings } from "@/lib/api";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

const QUERY_KEY = ["settings"];

export default function Settings() {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: QUERY_KEY, queryFn: () => api.get<AppSettings>("/settings") });
  const [days, setDays] = useState("");
  const [error, setError] = useState("");
  const [saved, setSaved] = useState(false);

  // Seed the field from the server copy, and again whenever a save returns a new one.
  useEffect(() => {
    if (q.data) setDays(String(q.data.staging_retention_days));
  }, [q.data]);

  const save = useMutation({
    mutationFn: (n: number) => api.put<AppSettings>("/settings", { staging_retention_days: n }),
    onSuccess: (data) => {
      qc.setQueryData(QUERY_KEY, data);
      setSaved(true);
    },
    onError: (err) => setError(err instanceof Error && err.message ? err.message : "Something went wrong"),
  });

  if (q.isLoading) return <p className="text-sm text-slate-500">Loading…</p>;
  if (q.isError || !q.data) {
    return (
      <p role="alert" className="text-sm text-red-600">
        Could not load settings.
      </p>
    );
  }
  const s = q.data;

  function submit(e: FormEvent) {
    e.preventDefault();
    setError("");
    setSaved(false);
    const t = days.trim();
    const n = Number(t);
    if (t === "" || !Number.isInteger(n) || n < s.staging_retention_days_min || n > s.staging_retention_days_max) {
      setError(
        `Enter a whole number of days between ${s.staging_retention_days_min} and ${s.staging_retention_days_max}.`,
      );
      return;
    }
    save.mutate(n);
  }

  const unchanged = days.trim() === String(s.staging_retention_days);

  return (
    <div className="space-y-6">
      <h1 className="text-xl font-semibold">Settings</h1>
      <section aria-labelledby="staging-title" className="max-w-xl space-y-3 rounded-lg border bg-white p-4">
        <h2 id="staging-title" className="text-base font-semibold">
          Local file retention
        </h2>
        <p className="text-sm text-slate-600">
          Backup files are first built in a local staging folder before being uploaded. Finished executions keep that
          local copy so uploads can be retried or downloaded; after the period below it is deleted. This does not
          affect files already uploaded to your storage destinations — that is set per job (keep last / keep days).
          Changes apply from the next cleanup run (every 6 hours), no restart needed.
        </p>
        <form onSubmit={submit} noValidate className="space-y-3">
          <div className="space-y-1">
            <Label htmlFor="staging-days">Keep local files for (days)</Label>
            <Input
              id="staging-days"
              type="number"
              inputMode="numeric"
              min={s.staging_retention_days_min}
              max={s.staging_retention_days_max}
              step={1}
              value={days}
              onChange={(e) => {
                setDays(e.target.value);
                setSaved(false);
              }}
              className="w-40"
            />
            <p className="text-xs text-slate-500">
              {s.staging_retention_days_min}–{s.staging_retention_days_max} days. Default: {s.staging_retention_days_default}.
            </p>
          </div>
          {error && (
            <p role="alert" className="text-sm text-red-600">
              {error}
            </p>
          )}
          {saved && (
            <p role="status" className="text-sm text-green-700">
              Saved. Local files are now kept for {s.staging_retention_days} {s.staging_retention_days === 1 ? "day" : "days"}.
            </p>
          )}
          <div className="flex gap-2">
            <Button type="submit" disabled={save.isPending || unchanged}>
              Save
            </Button>
            {s.staging_retention_days !== s.staging_retention_days_default && (
              <Button
                type="button"
                variant="ghost"
                disabled={save.isPending}
                onClick={() => setDays(String(s.staging_retention_days_default))}
              >
                Reset to default
              </Button>
            )}
          </div>
        </form>
      </section>
    </div>
  );
}

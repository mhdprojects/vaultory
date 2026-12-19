import { Badge } from "@/components/ui/badge";
import { cn } from "@/lib/utils";

const NEUTRAL = "bg-slate-100 text-slate-700";

// Covers execution (ExecStatus), destination (DestStatus) and health (HealthStatus) values.
const styles: Record<string, string> = {
  succeeded: "bg-green-100 text-green-800",
  healthy: "bg-green-100 text-green-800",
  running: "bg-blue-100 text-blue-800",
  uploading: "bg-blue-100 text-blue-800",
  queued: NEUTRAL,
  pending: NEUTRAL,
  partial: "bg-amber-100 text-amber-800",
  degraded: "bg-amber-100 text-amber-800",
  interrupted: "bg-amber-100 text-amber-800",
  skipped: NEUTRAL,
  cancelled: NEUTRAL,
  failed: "bg-red-100 text-red-800",
  unhealthy: "bg-red-100 text-red-800",
};

export function StatusBadge({ status, className }: { status: string; className?: string }) {
  const key = status || "unknown";
  const label = key.charAt(0).toUpperCase() + key.slice(1);
  return (
    <Badge variant="outline" className={cn("border-0 font-medium", styles[key] ?? NEUTRAL, className)}>
      {label}
    </Badge>
  );
}

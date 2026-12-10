import { Badge } from "@/components/ui/badge";
import type { Alert } from "@/lib/api";
import { alertTypeShort } from "@/lib/useAlerts";
import { cn } from "@/lib/utils";

/** A badge's tint by severity: red for critical, amber for a warning. */
export const severityTint: Record<Alert["severity"], string> = {
  CRITICAL: "border-status-critical/40 bg-status-critical/10 text-status-critical",
  WARN: "border-status-warning/40 bg-status-warning/10 text-status-warning",
};

/**
 * An alert's type ("Overheat", "Low battery"), tinted by its severity. With
 * no rule to name (the type is not known yet), the severity itself. more
 * says how many other open alerts the drone has besides this one.
 */
export function AlertTypeBadge({ rule, severity, more = 0, className }: { rule?: string; severity: Alert["severity"]; more?: number; className?: string }) {
  const word = severity === "CRITICAL" ? "Critical" : "Warning";
  return (
    <Badge variant="outline" data-severity={severity} className={cn("rounded-md", severityTint[severity], className)}>
      {rule ? alertTypeShort(rule) : word}
      {more > 0 && <span className="opacity-80">+{more}</span>}
      {rule && <span className="sr-only">, {word.toLowerCase()}</span>}
    </Badge>
  );
}

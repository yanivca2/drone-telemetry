import { Progress } from "@/components/ui/progress";
import { cn } from "@/lib/utils";

/** How a battery level reads: 50 % and up nominal, 20–49 % a warning, under 20 % critical. */
export function batteryTone(pct: number): "nominal" | "warning" | "critical" {
  return pct < 20 ? "critical" : pct < 50 ? "warning" : "nominal";
}

const barTone = {
  nominal: "[&>[data-slot=progress-indicator]]:bg-status-nominal",
  warning: "[&>[data-slot=progress-indicator]]:bg-status-warning",
  critical: "[&>[data-slot=progress-indicator]]:bg-status-critical",
};

/**
 * A battery level as a thin bar in its tone and, beside it, the number
 * (value "number", the default), the number with a percent sign
 * ("percent"), or the bar alone ("none", where a card shows the value
 * itself). A dash without a level.
 */
export function BatteryBar({
  pct,
  value = "number",
  size = "default",
  className,
}: {
  pct: number | undefined;
  value?: "number" | "percent" | "none";
  /** sm: the narrow bar of a phone card. full: as wide as its container. */
  size?: "default" | "sm" | "full";
  className?: string;
}) {
  if (pct === undefined) return <span className="text-muted-foreground">—</span>;
  const tone = batteryTone(pct);
  const level = Math.max(0, Math.min(100, pct));
  return (
    <span className={cn("inline-flex items-center gap-2", size === "full" && "flex w-full", className)}>
      {/* The kit's Progress draws value but does not hand it to the bar's ARIA attributes. */}
      <Progress
        value={level}
        aria-label="Battery"
        aria-valuenow={level}
        aria-valuetext={`${Math.round(pct)}%`}
        className={cn("h-1.5 bg-muted", size === "sm" ? "w-9" : size === "full" ? "w-full" : "w-14", barTone[tone])}
      />
      {value !== "none" && (
        <span className={cn("tabular-nums", tone === "critical" && "font-semibold text-status-critical")}>
          {Math.round(pct)}
          {value === "percent" && "%"}
        </span>
      )}
    </span>
  );
}

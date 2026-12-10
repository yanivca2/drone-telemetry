import { type MetricThresholds, breachLevel } from "@/lib/thresholds";
import { cn } from "@/lib/utils";

/**
 * A reading against its metric's thresholds (the server's rules): red with a
 * ▲ when it breaches the critical one, amber when the warning one, plain
 * otherwise, and a dash without a reading. The ▲ is explained once, in the
 * table's footer; screen readers hear "critical" instead.
 */
export function ThresholdValue({
  value,
  thresholds,
  digits = 1,
  unit = "",
  className,
}: {
  value: number | undefined;
  thresholds: MetricThresholds;
  digits?: number;
  /** Shown after the number; left out where the column header carries it. */
  unit?: string;
  className?: string;
}) {
  if (value === undefined) return <span className={cn("text-muted-foreground", className)}>—</span>;
  const level = breachLevel(value, thresholds);
  return (
    <span
      data-breach={level}
      className={cn("tabular-nums", level === "critical" && "font-semibold text-status-critical", level === "warning" && "font-medium text-status-warning", className)}
    >
      {level === "critical" && (
        <>
          <span aria-hidden="true">▲ </span>
          <span className="sr-only">critical, </span>
        </>
      )}
      {level === "warning" && <span className="sr-only">warning, </span>}
      {value.toFixed(digits)}
      {unit}
    </span>
  );
}

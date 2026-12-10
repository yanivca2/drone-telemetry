"use client";

import { useMemo, useState, useSyncExternalStore } from "react";
import { Area, CartesianGrid, ComposedChart, ErrorBar, Line, ReferenceArea, ReferenceLine, XAxis, YAxis } from "recharts";

import { Button } from "@/components/ui/button";
import { type ChartConfig, ChartContainer, ChartTooltip } from "@/components/ui/chart";
import { Skeleton } from "@/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import type { AlertRule, Metric } from "@/lib/api";
import { type ChartPoint, type ChartRange, chartRanges, isLiveRange, mergeSeries, rangeMs, useTelemetryHistory } from "@/lib/history";
import { alertTypeName } from "@/lib/useAlerts";
import { useNow } from "@/lib/useNow";
import { cn } from "@/lib/utils";

const metrics: { metric: Metric; label: string; unit: string }[] = [
  { metric: "motor_temp_c", label: "Temperature", unit: "°C" },
  { metric: "battery_pct", label: "Battery", unit: "%" },
  { metric: "signal_dbm", label: "Signal", unit: "dBm" },
];

const noSubscribe = () => () => {};

/** Far past any reading: the end of a threshold band, which the chart clips to its edge. */
const FAR = 1e9;

/** The ranges as words, for the figure's name. */
const rangeLabels: Record<ChartRange, string> = { "15m": "15 min", "1h": "1 h", "6h": "6 h", "24h": "24 h" };

/** A time on the chart in UTC, as the log view shows times: seconds for the short ranges. */
export const clock = (t: number, range: ChartRange) =>
  new Date(t).toLocaleTimeString("en-GB", {
    timeZone: "UTC",
    hour: "2-digit",
    minute: "2-digit",
    ...(range === "24h" || range === "6h" ? {} : { second: "2-digit" }),
  });

/**
 * The drone page's telemetry card: tabs for temperature, battery and signal;
 * ranges of 15m, 1h, 6h and 24h; a legend; then the chart. The line is the
 * server's bucketed history, with live frames of every class placed at
 * their timestamps for the two short ranges. On the 6 h and 24 h ranges,
 * whose buckets average minutes, a shaded band runs from each bucket's
 * minimum to its maximum, so a short peak the average smooths away still
 * shows. A dashed line marks each alert threshold for the metric, from the
 * server's rules, with a light band over the breaching side; a silent spell
 * shows as a gap.
 */
export function TelemetryChart({ droneId, rules, compact = false }: { droneId: string; rules: AlertRule[] | undefined; compact?: boolean }) {
  const [metric, setMetric] = useState<Metric>("motor_temp_c");
  const [range, setRange] = useState<ChartRange>("15m");
  const data = useTelemetryHistory(droneId, metric, range);
  const now = useNow();
  const from = now - rangeMs[range];
  const { history, live, fetchedAt } = data;
  const points = useMemo(() => withLoners(mergeSeries(history, fetchedAt, live.values(), metric, from)), [history, fetchedAt, live, metric, from]);
  // A drone's clock a little ahead of the browser's still shows its newest point.
  const end = Math.max(now, points.at(-1)?.t ?? now);
  // The axis follows the browser's clock: drawn on the client only, so the
  // server's render cannot disagree with it.
  const mounted = useSyncExternalStore(noSubscribe, () => true, () => false);
  const meta = metrics.find((m) => m.metric === metric)!;
  const thresholds = (rules ?? []).filter((r) => r.metric === metric);
  const config = { value: { label: meta.label, color: "var(--chart-1)" } } satisfies ChartConfig;
  const band = !isLiveRange(range);

  const ranges = (
    <ToggleGroup type="single" variant="outline" size="sm" aria-label="Range" value={range} onValueChange={(v) => v && setRange(v as ChartRange)} className="shrink-0">
      {chartRanges.map((r) => (
        <ToggleGroupItem key={r} value={r} className="h-7 px-2.5 text-xs data-[state=on]:bg-muted">
          {r}
        </ToggleGroupItem>
      ))}
    </ToggleGroup>
  );
  return (
    <Tabs value={metric} onValueChange={(v) => setMetric(v as Metric)} asChild>
      <section aria-labelledby="chart-heading" className="flex min-w-0 flex-col gap-3 rounded-xl border bg-card p-3.5 text-card-foreground shadow-sm sm:p-4">
        <div className="flex flex-wrap items-center gap-3">
          <h2 id="chart-heading" className="text-[15px] font-semibold">
            Telemetry
          </h2>
          {!compact && (
            <TabsList aria-label="Metric">
              {metrics.map((m) => (
                <TabsTrigger key={m.metric} value={m.metric} className="px-3 text-[13px]">
                  {m.label}
                </TabsTrigger>
              ))}
            </TabsList>
          )}
          <span className="flex-1" />
          {ranges}
        </div>
        {compact && (
          <TabsList aria-label="Metric" className="grid w-full grid-cols-3 group-data-[orientation=horizontal]/tabs:h-auto">
            {metrics.map((m) => (
              <TabsTrigger key={m.metric} value={m.metric} className="h-8 text-[13px]">
                {m.label}
              </TabsTrigger>
            ))}
          </TabsList>
        )}
        {/* Only the selected tab's panel is mounted. */}
        {metrics.map((m) => (
          <TabsContent key={m.metric} value={m.metric} className="flex flex-col gap-2">
            <ul aria-label="Legend" className="flex flex-wrap gap-x-3.5 gap-y-1 text-xs text-muted-foreground">
              <li className="flex items-center gap-1.5">
                <span aria-hidden="true" className="inline-block h-0.5 w-3.5 bg-foreground" />
                {meta.label === "Temperature" ? "Motor temperature" : meta.label} {meta.unit}
              </li>
              {thresholds.map((r) => (
                <li key={r.id} className="flex items-center gap-1.5">
                  <span aria-hidden="true" className={cn("inline-block w-3.5 border-t-2 border-dashed", r.severity === "CRITICAL" ? "border-status-critical" : "border-status-warning")} />
                  {r.severity === "CRITICAL" ? "Critical" : "Warning"}: {alertTypeName(r.id).toLowerCase()} {r.breach.op} {r.breach.value} {meta.unit}
                </li>
              ))}
            </ul>
            {data.error && !history ? (
              <div role="alert" className="flex flex-col items-start gap-2 rounded-lg border p-4 text-sm text-status-critical">
                Could not load the history: {data.error.message}
                <Button size="sm" variant="outline" onClick={() => void data.refetch()}>
                  Retry
                </Button>
              </div>
            ) : !mounted || (data.loading && !history) ? (
              <Skeleton role="status" aria-busy="true" aria-label="Loading the history" className={cn("w-full rounded-lg", compact ? "h-40" : "h-64")} />
            ) : (
              <figure aria-label={`${meta.label} over the last ${rangeLabels[range]}`} className="m-0">
                <ChartContainer config={config} className={cn("aspect-auto w-full", compact ? "h-40" : "h-64")} initialDimension={{ width: 640, height: 256 }}>
                  <ComposedChart data={points} margin={{ top: 8, right: 8, bottom: 0, left: 0 }}>
                    <CartesianGrid vertical={false} />
                    <XAxis dataKey="t" type="number" scale="time" domain={[from, end]} allowDataOverflow tickFormatter={(t: number) => clock(t, range)} minTickGap={40} />
                    <YAxis width={44} domain={["auto", "auto"]} />
                    <ChartTooltip
                      content={({ active, payload }) => (
                        <PointTooltip active={active} point={payload?.[0]?.payload as Point | undefined} range={range} unit={meta.unit} band={band} />
                      )}
                    />
                    {/* A light band over the breaching side of each threshold: above it for ">" rules, below for "<", clipped to the chart. */}
                    {thresholds.map((r) => (
                      <ReferenceArea
                        key={`${r.id}-band`}
                        {...(r.breach.op === ">" || r.breach.op === ">=" ? { y1: r.breach.value, y2: FAR } : { y1: -FAR, y2: r.breach.value })}
                        ifOverflow="hidden"
                        fill={r.severity === "CRITICAL" ? "var(--status-critical)" : "var(--status-warning)"}
                        fillOpacity={0.08}
                        stroke="none"
                        className="threshold-band"
                        data-severity={r.severity}
                      />
                    ))}
                    {thresholds.map((r) => (
                      <ReferenceLine
                        key={r.id}
                        y={r.breach.value}
                        ifOverflow="extendDomain"
                        strokeDasharray="6 4"
                        stroke={r.severity === "CRITICAL" ? "var(--status-critical)" : "var(--status-warning)"}
                      />
                    ))}
                    {band && (
                      <Area dataKey="band" type="linear" isAnimationActive={false} connectNulls={false} stroke="none" fill="var(--color-value)" fillOpacity={0.2} activeDot={false} />
                    )}
                    {/* A bucket with no neighbour makes no line or area: a dot, and its band as a whisker. */}
                    <Line dataKey="value" type="linear" dot={LonerDot} isAnimationActive={false} connectNulls={false} stroke="var(--color-value)" strokeWidth={2}>
                      {band && <ErrorBar dataKey="spread" direction="y" width={6} stroke="var(--color-value)" strokeWidth={1.5} />}
                    </Line>
                  </ComposedChart>
                </ChartContainer>
                {points.length === 0 ? (
                  <figcaption className="text-sm text-muted-foreground">No telemetry in this range</figcaption>
                ) : (
                  band && <figcaption className="text-xs text-muted-foreground">Line: average. Shaded: minimum to maximum.</figcaption>
                )}
              </figure>
            )}
          </TabsContent>
        ))}
      </section>
    </Tabs>
  );
}

/** A point as drawn: loner marks a bucket with no neighbour to join; spread is its band as offsets from the average. */
type Point = ChartPoint & { loner: boolean; spread?: [number, number] };

/** points with each lone bucket marked, and its band as an error bar's offsets. */
function withLoners(points: ChartPoint[]): Point[] {
  return points.map((p, i) => {
    const loner = p.value !== null && points[i - 1]?.value == null && points[i + 1]?.value == null;
    return loner && p.band ? { ...p, loner, spread: [p.value! - p.band[0], p.band[1] - p.value!] } : { ...p, loner };
  });
}

/** A dot for a lone bucket only; the line draws the others. */
function LonerDot({ cx, cy, payload }: { cx?: number; cy?: number; payload?: unknown }) {
  return (payload as Point | undefined)?.loner ? <circle cx={cx} cy={cy} r={3} fill="var(--color-value)" /> : <g />;
}

/**
 * The point under the pointer: its time, and its value or, where the band
 * is drawn, its average and its minimum and maximum where known.
 */
function PointTooltip({ active, point: p, range, unit, band }: { active?: boolean; point?: Point; range: ChartRange; unit: string; band: boolean }) {
  if (!active || !p || p.value === null) return null;
  const rows: [string, number | null][] = band ? [["Average", p.value], ["Minimum", p.min], ["Maximum", p.max]] : [["Value", p.value]];
  return (
    <div className="grid min-w-32 gap-1 rounded-lg border bg-background px-2.5 py-1.5 text-xs shadow-xl">
      <span className="font-medium">{clock(p.t, range)}</span>
      <dl className="grid grid-cols-[auto_auto] gap-x-3 gap-y-0.5">
        {rows.map(([label, x]) =>
          x === null ? null : (
            <div key={label} className="contents">
              <dt className="text-muted-foreground">{label}</dt>
              <dd className="text-right font-mono tabular-nums">{`${+x.toFixed(1)} ${unit}`}</dd>
            </div>
          ),
        )}
      </dl>
    </div>
  );
}

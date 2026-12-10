"use client";

import { useMemo, useState, useSyncExternalStore } from "react";
import { CartesianGrid, Line, LineChart, ReferenceLine, XAxis, YAxis } from "recharts";

import { Button } from "@/components/ui/button";
import { type ChartConfig, ChartContainer, ChartTooltip, ChartTooltipContent } from "@/components/ui/chart";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import type { AlertRule, Metric } from "@/lib/api";
import { type ChartRange, chartRanges, mergeSeries, rangeMs, useTelemetryHistory } from "@/lib/history";
import { ruleLabel } from "@/lib/useAlerts";
import { useNow } from "@/lib/useNow";

const metrics: { metric: Metric; label: string; unit: string }[] = [
  { metric: "motor_temp_c", label: "Temperature", unit: "°C" },
  { metric: "battery_pct", label: "Battery", unit: "%" },
  { metric: "signal_dbm", label: "Signal", unit: "dBm" },
];

const noSubscribe = () => () => {};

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
 * The Drone Inspector's telemetry chart: tabs for temperature, battery and
 * signal; ranges of 15 min, 1 h, 6 h and 24 h. The line is the server's
 * bucketed history, with live frames of every class placed at their
 * timestamps for the two short ranges. A dashed line marks each alert
 * threshold for the metric, from the server's rules; a silent spell shows
 * as a gap.
 */
export function TelemetryChart({ droneId, rules }: { droneId: string; rules: AlertRule[] | undefined }) {
  const [metric, setMetric] = useState<Metric>("motor_temp_c");
  const [range, setRange] = useState<ChartRange>("15m");
  const data = useTelemetryHistory(droneId, metric, range);
  const now = useNow();
  const from = now - rangeMs[range];
  const { history, live, fetchedAt } = data;
  const points = useMemo(() => mergeSeries(history, fetchedAt, live.values(), metric, from), [history, fetchedAt, live, metric, from]);
  // A drone's clock a little ahead of the browser's still shows its newest point.
  const end = Math.max(now, points.at(-1)?.t ?? now);
  // The axis follows the browser's clock: drawn on the client only, so the
  // server's render cannot disagree with it.
  const mounted = useSyncExternalStore(noSubscribe, () => true, () => false);
  const meta = metrics.find((m) => m.metric === metric)!;
  const thresholds = (rules ?? []).filter((r) => r.metric === metric);
  const config = { value: { label: meta.label, color: "var(--chart-1)" } } satisfies ChartConfig;

  return (
    <section aria-labelledby="chart-heading" className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 id="chart-heading" className="text-lg font-semibold">
          Telemetry
        </h2>
        <div role="group" aria-label="Range" className="flex gap-1">
          {chartRanges.map((r) => (
            <Button key={r} size="sm" variant={r === range ? "default" : "outline"} aria-pressed={r === range} onClick={() => setRange(r)}>
              {rangeLabels[r]}
            </Button>
          ))}
        </div>
      </div>
      <Tabs value={metric} onValueChange={(v) => setMetric(v as Metric)}>
        <TabsList aria-label="Metric">
          {metrics.map((m) => (
            <TabsTrigger key={m.metric} value={m.metric}>
              {m.label}
            </TabsTrigger>
          ))}
        </TabsList>
        {/* Only the selected tab's panel is mounted. */}
        {metrics.map((m) => (
          <TabsContent key={m.metric} value={m.metric} className="flex flex-col gap-3">
            {thresholds.length > 0 && (
              <ul aria-label="Thresholds" className="flex flex-wrap gap-x-4 text-xs text-muted-foreground">
                {thresholds.map((r) => (
                  <li key={r.id}>
                    <span aria-hidden="true">┄ </span>
                    {ruleLabel(r.id)} ({r.severity === "CRITICAL" ? "critical" : "warning"}): {r.breach.op} {r.breach.value} {meta.unit}
                  </li>
                ))}
              </ul>
            )}
            {data.error && !history ? (
              <div role="alert" className="flex flex-col items-start gap-2 rounded-lg border p-4 text-sm text-status-critical">
                Could not load the history: {data.error.message}
                <Button size="sm" variant="outline" onClick={() => void data.refetch()}>
                  Retry
                </Button>
              </div>
            ) : !mounted || (data.loading && !history) ? (
              <div aria-busy="true" aria-label="Loading the history" className="h-64 w-full animate-pulse rounded-lg bg-muted" />
            ) : (
              <figure aria-label={`${meta.label} over the last ${rangeLabels[range]}`} className="m-0">
                <ChartContainer config={config} className="aspect-auto h-64 w-full" initialDimension={{ width: 640, height: 256 }}>
                  <LineChart data={points} margin={{ top: 8, right: 8, bottom: 0, left: 0 }}>
                    <CartesianGrid vertical={false} />
                    <XAxis dataKey="t" type="number" scale="time" domain={[from, end]} allowDataOverflow tickFormatter={(t: number) => clock(t, range)} minTickGap={40} />
                    <YAxis width={44} domain={["auto", "auto"]} />
                    <ChartTooltip content={<ChartTooltipContent labelFormatter={(_, p) => clock(Number(p[0]?.payload?.t), range)} />} />
                    {thresholds.map((r) => (
                      <ReferenceLine
                        key={r.id}
                        y={r.breach.value}
                        ifOverflow="extendDomain"
                        strokeDasharray="6 4"
                        stroke={r.severity === "CRITICAL" ? "var(--status-critical)" : "var(--status-warning)"}
                      />
                    ))}
                    <Line dataKey="value" type="linear" dot={false} isAnimationActive={false} connectNulls={false} stroke="var(--color-value)" strokeWidth={2} />
                  </LineChart>
                </ChartContainer>
                {points.length === 0 && <figcaption className="text-sm text-muted-foreground">No telemetry in this range</figcaption>}
              </figure>
            )}
          </TabsContent>
        ))}
      </Tabs>
    </section>
  );
}

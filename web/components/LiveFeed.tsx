"use client";

import { useReportConnection } from "@/lib/connection";

import { useLiveFeed } from "./useLiveFeed";

const levelColors: Record<string, string> = {
  DEBUG: "text-muted-foreground",
  INFO: "text-sky-700 dark:text-sky-400",
  WARN: "text-status-warning",
  ERROR: "text-status-critical",
  CRITICAL: "text-status-critical font-semibold",
};

function time(timestamp: string): string {
  return timestamp.slice(11, 23); // HH:MM:SS.mmm from the server's RFC 3339 UTC
}

/** Version 0 of the dashboard: a telemetry card and the newest log lines. */
export function LiveFeed({ url }: { url: string }) {
  const { lines, latest, connection } = useLiveFeed(url);
  // The top bar's ConnectionBadge shows it.
  useReportConnection(connection);

  return (
    <div className="flex w-full flex-col gap-6">
      <section aria-labelledby="telemetry-heading" className="rounded-lg border bg-card p-4 text-card-foreground">
        <h2 id="telemetry-heading" className="mb-3 text-lg font-semibold">
          Latest telemetry
        </h2>
        {latest ? (
          <dl className="grid grid-cols-2 gap-x-6 gap-y-1 text-sm sm:grid-cols-4">
            <dt className="text-muted-foreground">Drone</dt>
            <dd>{latest.drone_id}</dd>
            <dt className="text-muted-foreground">Status</dt>
            <dd>{latest.status}</dd>
            <dt className="text-muted-foreground">Battery</dt>
            <dd>{latest.battery_pct.toFixed(1)}%</dd>
            <dt className="text-muted-foreground">Motor temperature</dt>
            <dd>{latest.motor_temp_c.toFixed(1)} °C</dd>
            <dt className="text-muted-foreground">Signal</dt>
            <dd>{latest.signal_dbm.toFixed(0)} dBm</dd>
            <dt className="text-muted-foreground">Location</dt>
            <dd>
              {latest.location.lat.toFixed(4)}, {latest.location.lon.toFixed(4)}
            </dd>
            <dt className="text-muted-foreground">Updated</dt>
            <dd>{time(latest.timestamp)}</dd>
          </dl>
        ) : (
          <p className="text-sm text-muted-foreground">No telemetry yet.</p>
        )}
      </section>

      <section aria-labelledby="logs-heading">
        <h2 id="logs-heading" className="mb-3 text-lg font-semibold">
          Live logs
        </h2>
        {lines.length === 0 ? (
          <p className="text-sm text-muted-foreground">Waiting for log lines…</p>
        ) : (
          <ol aria-label="Log lines" className="font-mono text-xs leading-6">
            {lines.map((line) => (
              <li key={line.id} className="flex gap-3 whitespace-nowrap">
                <span className="text-muted-foreground">{time(line.timestamp)}</span>
                <span>{line.drone_id}</span>
                <span className={`w-16 ${levelColors[line.level] ?? ""}`}>{line.level}</span>
                <span className="truncate">{line.message}</span>
              </li>
            ))}
          </ol>
        )}
      </section>
    </div>
  );
}

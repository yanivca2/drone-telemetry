"use client";

import { useLiveFeed } from "./useLiveFeed";

const connectionLabels = {
  connecting: "Connecting…",
  live: "Live",
  reconnecting: "Reconnecting…",
} as const;

const levelColors: Record<string, string> = {
  DEBUG: "text-zinc-500 dark:text-zinc-400",
  INFO: "text-sky-700 dark:text-sky-400",
  WARN: "text-amber-700 dark:text-amber-400",
  ERROR: "text-red-700 dark:text-red-400",
  CRITICAL: "text-red-800 font-semibold dark:text-red-300",
};

function time(timestamp: string): string {
  return timestamp.slice(11, 23); // HH:MM:SS.mmm from the server's RFC 3339 UTC
}

/** Version 0 of the dashboard: a telemetry card and the newest log lines. */
export function LiveFeed({ url }: { url: string }) {
  const { lines, latest, connection } = useLiveFeed(url);

  return (
    <div className="flex w-full max-w-5xl flex-col gap-6">
      <p role="status" aria-label="Connection" className="text-sm text-zinc-600 dark:text-zinc-400">
        {connectionLabels[connection]}
      </p>

      <section aria-labelledby="telemetry-heading" className="rounded-lg border border-zinc-200 p-4 dark:border-zinc-800">
        <h2 id="telemetry-heading" className="mb-3 text-lg font-semibold">
          Latest telemetry
        </h2>
        {latest ? (
          <dl className="grid grid-cols-2 gap-x-6 gap-y-1 text-sm sm:grid-cols-4">
            <dt className="text-zinc-500 dark:text-zinc-400">Drone</dt>
            <dd>{latest.drone_id}</dd>
            <dt className="text-zinc-500 dark:text-zinc-400">Status</dt>
            <dd>{latest.status}</dd>
            <dt className="text-zinc-500 dark:text-zinc-400">Battery</dt>
            <dd>{latest.battery_pct.toFixed(1)}%</dd>
            <dt className="text-zinc-500 dark:text-zinc-400">Motor temperature</dt>
            <dd>{latest.motor_temp_c.toFixed(1)} °C</dd>
            <dt className="text-zinc-500 dark:text-zinc-400">Signal</dt>
            <dd>{latest.signal_dbm.toFixed(0)} dBm</dd>
            <dt className="text-zinc-500 dark:text-zinc-400">Location</dt>
            <dd>
              {latest.location.lat.toFixed(4)}, {latest.location.lon.toFixed(4)}
            </dd>
            <dt className="text-zinc-500 dark:text-zinc-400">Updated</dt>
            <dd>{time(latest.timestamp)}</dd>
          </dl>
        ) : (
          <p className="text-sm text-zinc-500 dark:text-zinc-400">No telemetry yet.</p>
        )}
      </section>

      <section aria-labelledby="logs-heading">
        <h2 id="logs-heading" className="mb-3 text-lg font-semibold">
          Live logs
        </h2>
        {lines.length === 0 ? (
          <p className="text-sm text-zinc-500 dark:text-zinc-400">Waiting for log lines…</p>
        ) : (
          <ol aria-label="Log lines" className="font-mono text-xs leading-6">
            {lines.map((line) => (
              <li key={line.id} className="flex gap-3 whitespace-nowrap">
                <span className="text-zinc-500 dark:text-zinc-400">{time(line.timestamp)}</span>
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

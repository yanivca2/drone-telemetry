"use client";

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

/** Version 0 of the live log view: the fleet's newest log lines (E7 replaces it). */
export function LiveFeed() {
  const { lines } = useLiveFeed();

  return (
    <div className="flex w-full flex-col gap-6">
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

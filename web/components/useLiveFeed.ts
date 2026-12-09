"use client";

import { useRef, useState } from "react";

import type { LogLine, TelemetryFrame } from "@/lib/live";
import { useLiveStream } from "@/lib/liveSocket";

/** A received log line with an ID unique within this page, for React keys. */
export type ReceivedLine = LogLine & { id: number };

/** How many log lines version 0 keeps; the real log view (E7) has its own ring buffer. */
export const MAX_LINES = 200;

export type LiveFeed = {
  /** Newest first, at most MAX_LINES. A line delivered twice appears twice. */
  lines: ReceivedLine[];
  /** The newest telemetry frame received, if any. */
  latest: TelemetryFrame | null;
};

/** Keeps the newest log lines and telemetry frame of the whole fleet, from the app's LiveSocket. */
export function useLiveFeed(): LiveFeed {
  const [lines, setLines] = useState<ReceivedLine[]>([]);
  const [latest, setLatest] = useState<TelemetryFrame | null>(null);
  const nextId = useRef(0);

  useLiveStream("logs", undefined, {
    onEvent: (data) => {
      // A retried batch can deliver the same line again, so key on a local ID.
      const line = { ...(data as LogLine), id: nextId.current++ };
      setLines((prev) => [line, ...prev].slice(0, MAX_LINES));
    },
  });
  useLiveStream("telemetry", undefined, { onEvent: (data) => setLatest(data as TelemetryFrame) });

  return { lines, latest };
}

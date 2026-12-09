"use client";

import { useRef, useState } from "react";

import type { LogEntry, LogLine } from "@/lib/live";
import { LogBuffer } from "@/lib/logBuffer";
import { useLiveStream } from "@/lib/liveSocket";

import { LogTail } from "./LogTail";

/**
 * The fleet's live log lines. Lines go into a 5,000-line ring held outside
 * React, which the tail renders once per animation frame; the ring keeps its
 * lines while the page is hidden.
 */
export function LiveLogView() {
  const [buffer] = useState(() => new LogBuffer<LogEntry>());
  const nextId = useRef(0);

  useLiveStream("logs", undefined, {
    // A retried batch can deliver the same line again, so key on a local ID.
    onEvent: (data) => buffer.push({ ...(data as LogLine), id: nextId.current++ }),
  });

  return (
    <section aria-labelledby="logs-heading" className="flex flex-col gap-3">
      <h2 id="logs-heading" className="text-lg font-semibold">
        Live logs
      </h2>
      <LogTail buffer={buffer} />
    </section>
  );
}

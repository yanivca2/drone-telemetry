"use client";

import { useEffect, useState } from "react";

import type { SocketState } from "@/lib/connection";
import { type LogLine, type TelemetryFrame, V0_SUBSCRIPTIONS, parseLiveEvent } from "@/lib/live";

/** A received log line with an ID unique within this page, for React keys. */
export type ReceivedLine = LogLine & { id: number };

/** How many log lines version 0 keeps; the real log view (E7) has its own ring buffer. */
export const MAX_LINES = 200;

/** Pause before reconnecting after the socket closes (version 0; E6 adds backoff). */
export const RECONNECT_DELAY_MS = 1000;


export type LiveFeed = {
  /** Newest first, at most MAX_LINES. A line delivered twice appears twice. */
  lines: ReceivedLine[];
  /** The newest telemetry frame received, if any. */
  latest: TelemetryFrame | null;
  connection: SocketState;
};

/** Connects to the server's /ws and keeps the newest log lines and telemetry frame. */
export function useLiveFeed(url: string): LiveFeed {
  const [lines, setLines] = useState<ReceivedLine[]>([]);
  const [latest, setLatest] = useState<TelemetryFrame | null>(null);
  const [connection, setConnection] = useState<SocketState>("connecting");

  useEffect(() => {
    let socket: WebSocket | null = null;
    let retry: ReturnType<typeof setTimeout> | undefined;
    let stopped = false;
    let nextId = 0;

    const connect = () => {
      const ws = new WebSocket(url);
      socket = ws;
      ws.addEventListener("open", () => {
        for (const sub of V0_SUBSCRIPTIONS) ws.send(JSON.stringify(sub));
        setConnection("live");
      });
      ws.addEventListener("message", (e: MessageEvent) => {
        const event = parseLiveEvent(e.data);
        if (event?.stream === "logs") {
          // A retried batch can deliver the same line again, so key on a local ID.
          const line = { ...event.data, id: nextId++ };
          setLines((prev) => [line, ...prev].slice(0, MAX_LINES));
        } else if (event?.stream === "telemetry") {
          setLatest(event.data);
        }
      });
      ws.addEventListener("close", () => {
        if (stopped) return;
        setConnection("reconnecting");
        retry = setTimeout(connect, RECONNECT_DELAY_MS);
      });
    };
    connect();

    return () => {
      stopped = true;
      clearTimeout(retry);
      socket?.close();
      // When the page is only hidden (Activity), it reconnects on return;
      // until then it is not live.
      setConnection("connecting");
    };
  }, [url]);

  return { lines, latest, connection };
}

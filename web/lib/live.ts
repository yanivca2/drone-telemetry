import type { components } from "./types";

/** A log line as the server streams it (stream "logs") and stores it (GET /api/logs). */
export type LogLine = components["schemas"]["LogLine"];

/** A log line as the log view holds it, with an ID unique within the page for React keys. */
export type LogEntry = LogLine & { id: number };

/**
 * How the server classed a streamed frame: `current` and `stale` frames
 * became the drone's latest state (`stale` ones are older than STALE_AFTER);
 * a `history` frame arrived late and only fills in the chart.
 */
export type FrameClass = "current" | "stale" | "history";

/** A telemetry frame as the server streams it (stream "telemetry"). */
export type TelemetryFrame = {
  drone_id: string;
  boot_id: string;
  seq: number;
  timestamp: string;
  location: { lat: number; lon: number };
  battery_pct: number;
  signal_dbm: number;
  motor_temp_c: number;
  status: string;
  class: FrameClass;
};

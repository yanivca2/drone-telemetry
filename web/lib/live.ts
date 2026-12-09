/** A log line as the server streams it (stream "logs"). */
export type LogLine = {
  drone_id: string;
  boot_id: string;
  seq: number;
  source: string;
  level: string;
  timestamp: string;
  error_code: number;
  flow_id: number;
  message: string;
  location?: { lat: number; lon: number };
  firmware_ver?: string;
};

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
};

/**
 * The subscriptions version 0 asks for on connecting: every drone's logs and
 * telemetry. The server sends only what a client subscribes to.
 */
export const V0_SUBSCRIPTIONS = [
  { type: "subscribe", sub: "logs", stream: "logs" },
  { type: "subscribe", sub: "telemetry", stream: "telemetry" },
] as const;

/** A server message: {"type":"event","sub":"logs","stream":"logs","seq":1,"data":{...}}. */
export type LiveEvent =
  | { type: "event"; stream: "logs"; seq: number; data: LogLine }
  | { type: "event"; stream: "telemetry"; seq: number; data: TelemetryFrame };

/** Parses a WebSocket message, returning null for anything that is not a known event. */
export function parseLiveEvent(raw: unknown): LiveEvent | null {
  if (typeof raw !== "string") return null;
  let msg: unknown;
  try {
    msg = JSON.parse(raw);
  } catch {
    return null;
  }
  if (typeof msg !== "object" || msg === null) return null;
  const m = msg as { type?: unknown; stream?: unknown; seq?: unknown; data?: unknown };
  if (m.type !== "event" || typeof m.seq !== "number" || typeof m.data !== "object" || m.data === null) {
    return null;
  }
  if (m.stream === "logs" || m.stream === "telemetry") return m as LiveEvent;
  return null;
}

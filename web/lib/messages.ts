/**
 * Type guards for what the server sends on /ws (central server design,
 * "Protocol"). The LiveSocket checks every message with them before any view
 * sees it, so a malformed message is dropped at the boundary rather than
 * crashing a view.
 */

import type { Alert, Command, DroneState, FleetSummary } from "./api";
import type { LogLine, TelemetryFrame } from "./live";
import type { StreamName } from "./socket";

/** A message from the server, checked. */
export type ServerMessage =
  | { type: "event"; sub: string; seq: number; data: unknown }
  | { type: "skipped"; sub: string; seq: number; count: number }
  | { type: "resync"; sub: string; seq: number }
  | { type: "error"; sub: string; seq?: number; code: string; message: string }
  | { type: "heartbeat"; seq: number };

type Obj = Record<string, unknown>;

const isObj = (v: unknown): v is Obj => typeof v === "object" && v !== null && !Array.isArray(v);
const isStr = (v: unknown): v is string => typeof v === "string";
const isNum = (v: unknown): v is number => typeof v === "number" && Number.isFinite(v);
const isInt = (v: unknown): v is number => Number.isSafeInteger(v);
const optional = (v: unknown, check: (v: unknown) => boolean) => v === undefined || check(v);
const oneOf =
  <T extends string>(...values: T[]) =>
  (v: unknown): v is T =>
    values.includes(v as T);

const isLocation = (v: unknown) => isObj(v) && isNum(v.lat) && isNum(v.lon);
const isLevel = oneOf("DEBUG", "INFO", "WARN", "ERROR", "CRITICAL", "UNKNOWN");
const isSource = oneOf("kernel", "agent", "server");
const isPresence = oneOf("ONLINE", "OFFLINE", "UNKNOWN");
const isFrameClass = oneOf("current", "stale", "history");

/** A log line (stream "logs"). */
export function isLogLine(v: unknown): v is LogLine {
  return (
    isObj(v) &&
    isStr(v.drone_id) &&
    isStr(v.boot_id) &&
    isInt(v.seq) &&
    isSource(v.source) &&
    isLevel(v.level) &&
    isStr(v.timestamp) &&
    isNum(v.error_code) &&
    isNum(v.flow_id) &&
    isStr(v.message) &&
    optional(v.location, isLocation) &&
    optional(v.firmware_ver, isStr) &&
    optional(v.late, (l) => typeof l === "boolean")
  );
}

/** An alert severity. */
function isSeverity(v: unknown): boolean {
  return v === "WARN" || v === "CRITICAL";
}

/** A drone's state (a fleet delta, or an item of one). */
export function isDroneState(v: unknown): v is DroneState {
  return (
    isObj(v) &&
    v.kind === "drone" &&
    isStr(v.drone_id) &&
    isPresence(v.status) &&
    isInt(v.open_alerts) &&
    optional(v.worst_severity, isSeverity) &&
    isStr(v.version) &&
    optional(v.flight_status, isStr) &&
    optional(v.battery_pct, isNum) &&
    optional(v.motor_temp_c, isNum) &&
    optional(v.last_seen_at, isStr)
  );
}

function isFleetSummary(v: unknown): v is FleetSummary {
  return isObj(v) && v.kind === "summary" && [v.total, v.online, v.offline, v.unknown, v.open_alerts, v.unacknowledged_alerts].every(isInt) && isStr(v.at);
}

/** A fleet stream event: a batch of deltas, one delta, or the counts. */
export function isFleetData(v: unknown): boolean {
  if (!isObj(v)) return false;
  if (v.kind === "drones") return Array.isArray(v.drones) && v.drones.every(isDroneState);
  return isDroneState(v) || isFleetSummary(v);
}

/** A telemetry frame (stream "telemetry"). */
export function isTelemetryFrame(v: unknown): v is TelemetryFrame {
  return (
    isObj(v) &&
    isStr(v.drone_id) &&
    isStr(v.boot_id) &&
    isInt(v.seq) &&
    isStr(v.timestamp) &&
    isLocation(v.location) &&
    isNum(v.battery_pct) &&
    isNum(v.signal_dbm) &&
    isNum(v.motor_temp_c) &&
    isStr(v.status) &&
    isFrameClass(v.class)
  );
}

/** An alert change on the alerts stream: what happened, and the alert after it. */
export type AlertEvent = Alert & { kind: "alert"; event: "opened" | "updated" | "acknowledged" | "resolved" | "replaced" };

const alertEvents = ["opened", "updated", "acknowledged", "resolved", "replaced"];
const alertStatuses = ["ACTIVE", "ACKNOWLEDGED", "RESOLVED"];

/** An alert, as the API and the alerts stream send it. */
export function isAlert(v: unknown): v is Alert {
  return (
    isObj(v) &&
    isStr(v.alert_id) &&
    isStr(v.drone_id) &&
    isStr(v.rule) &&
    isSeverity(v.severity) &&
    alertStatuses.includes(v.status as string) &&
    isStr(v.opened_at) &&
    (v.acknowledged_at === null || isStr(v.acknowledged_at)) &&
    (v.resolved_at === null || isStr(v.resolved_at)) &&
    [v.first_value, v.last_value, v.peak_value].every(isNum) &&
    isInt(v.breach_count) &&
    isStr(v.last_breach_at) &&
    optional(v.version, isStr)
  );
}

/** An alerts stream event. */
export function isAlertEvent(v: unknown): v is AlertEvent {
  return isObj(v) && v.kind === "alert" && alertEvents.includes(v.event as string) && isAlert(v);
}

/** A command change on the commands stream: the command as it stands. */
export type CommandEvent = Command & { kind: "command" };

const commandTypes = ["RETURN_TO_BASE", "SET_REPORTING_INTERVAL"];
const commandStatuses = ["PENDING", "DELIVERED", "COMPLETED", "FAILED", "TIMED_OUT"];
const isNullableStr = (v: unknown) => v === null || isStr(v);

const isLateResult = (v: unknown) =>
  isObj(v) && ["received", "completed", "failed"].includes(v.state as string) && optional(v.detail, isStr) && isStr(v.received_at);

/** A command, as the API and the commands stream send it. */
export function isCommand(v: unknown): v is Command {
  return (
    isObj(v) &&
    isStr(v.command_id) &&
    isStr(v.drone_id) &&
    commandTypes.includes(v.type as string) &&
    isObj(v.params) &&
    optional(v.params.interval_ms, isInt) &&
    commandStatuses.includes(v.status as string) &&
    isStr(v.created_at) &&
    isStr(v.expires_at) &&
    isNullableStr(v.delivered_at) &&
    isNullableStr(v.finished_at) &&
    isNullableStr(v.detail) &&
    isNullableStr(v.idempotency_key) &&
    (v.late_result === null || isLateResult(v.late_result))
  );
}

/** A commands stream event. */
export function isCommandEvent(v: unknown): v is CommandEvent {
  return isObj(v) && v.kind === "command" && isCommand(v);
}

/** Each stream's event data check. */
const eventData: Record<StreamName, (v: unknown) => boolean> = {
  logs: isLogLine,
  fleet: isFleetData,
  telemetry: isTelemetryFrame,
  alerts: isAlertEvent,
  commands: isCommandEvent,
};

/** Whether data is a valid event of stream. */
export function isEventData(stream: StreamName, data: unknown): boolean {
  return eventData[stream](data);
}

/**
 * The message, if it is one the protocol defines with every field it needs;
 * otherwise null. Event data is checked separately, against the stream of
 * the subscription it names (isEventData).
 */
export function parseMessage(v: unknown): ServerMessage | null {
  if (!isObj(v)) return null;
  const { type, sub, seq } = v;
  switch (type) {
    case "event":
      return isStr(sub) && isInt(seq) && "data" in v ? { type, sub, seq, data: v.data } : null;
    case "skipped":
      return isStr(sub) && isInt(seq) && isInt(v.count) && v.count > 0 ? { type, sub, seq, count: v.count } : null;
    case "resync":
      return isStr(sub) && isInt(seq) ? { type, sub, seq } : null;
    case "error":
      // A refusal without its code or text still ends the subscription.
      return isStr(sub) && optional(seq, isInt) ? { type, sub, seq: seq as number | undefined, code: isStr(v.code) ? v.code : "error", message: isStr(v.message) ? v.message : "" } : null;
    case "heartbeat":
      return isInt(seq) ? { type, seq } : null;
    default:
      return null;
  }
}

import type { StreamFilter } from "./socket";

/** The log view's minimum level: All, Info, Warn or Critical. */
export type MinLevel = "all" | "info" | "warn" | "critical";
/** The log view's source filter: both, kernel only or agent only. */
export type SourceFilter = "all" | "kernel" | "agent";

/** The live log view's filters, as kept in the URL (?severity=warn&source=kernel&device=drn-0042). */
export type LogFilters = {
  level: MinLevel;
  source: SourceFilter;
  /** Device search: a known drone ID filters on the server, other text in the browser; "" shows all. */
  device: string;
};

export const minLevels: { level: MinLevel; label: string }[] = [
  { level: "all", label: "All" },
  { level: "info", label: "Info" },
  { level: "warn", label: "Warn" },
  { level: "critical", label: "Critical" },
];

export const sources: { source: SourceFilter; label: string }[] = [
  { source: "all", label: "All" },
  { source: "kernel", label: "Kernel" },
  { source: "agent", label: "Agent" },
];

/**
 * The levels each minimum keeps. All sends no severity, so DEBUG and UNKNOWN
 * lines come too; Critical keeps ERROR and CRITICAL.
 */
const severities: Record<MinLevel, string[] | undefined> = {
  all: undefined,
  info: ["INFO", "WARN", "ERROR", "CRITICAL"],
  warn: ["WARN", "ERROR", "CRITICAL"],
  critical: ["ERROR", "CRITICAL"],
};

/** Reads the filters from URL search params, ignoring values it does not know. */
export function parseLogFilters(params: URLSearchParams): LogFilters {
  const level = params.get("severity") ?? "";
  const source = params.get("source") ?? "";
  return {
    level: minLevels.some((m) => m.level === level) ? (level as MinLevel) : "all",
    source: sources.some((s) => s.source === source) ? (source as SourceFilter) : "all",
    device: params.get("device") ?? "",
  };
}

/** Writes the filters into params, leaving other params alone and defaults out. */
export function writeLogFilters(params: URLSearchParams, f: LogFilters): URLSearchParams {
  const next = new URLSearchParams(params);
  const set = (key: string, value: string, unset: string) => (value === unset ? next.delete(key) : next.set(key, value));
  set("severity", f.level, "all");
  set("source", f.source, "all");
  set("device", f.device, "");
  return next;
}

/**
 * The server-side part of the filters: the subscription's filter, which the
 * REST backfill takes too. droneId is the device search when it names a
 * known drone.
 */
export function serverFilter(f: LogFilters, droneId: string | undefined): StreamFilter {
  const filter: StreamFilter = {};
  if (droneId) filter.drone_id = droneId;
  const severity = severities[f.level];
  if (severity) filter.severity = severity;
  if (f.source !== "all") filter.source = f.source;
  return filter;
}

import type { StreamFilter } from "./socket";

/** The log view's minimum level: All (everything), Info+, Warn+, Error+ or Critical (CRITICAL alone). */
export type MinLevel = "all" | "info" | "warn" | "err" | "critical";
/** The log view's source filter: both, kernel only or agent only. */
export type SourceFilter = "all" | "kernel" | "agent";

/**
 * The live log view's filters, as kept in the URL
 * (?severity=all&source=kernel&device=drn-0042). A value at its view's
 * default stays out of the URL.
 */
export type LogFilters = {
  level: MinLevel;
  source: SourceFilter;
  /** Device search: a known drone ID filters on the server, other text in the browser; "" shows all. */
  device: string;
};

export const minLevels: { level: MinLevel; label: string }[] = [
  { level: "all", label: "All" },
  { level: "info", label: "Info+" },
  { level: "warn", label: "Warn+" },
  { level: "err", label: "Error+" },
  { level: "critical", label: "Critical" },
];

export const sources: { source: SourceFilter; label: string }[] = [
  { source: "all", label: "All" },
  { source: "kernel", label: "Kernel" },
  { source: "agent", label: "Agent" },
];

/**
 * The levels each minimum keeps. All sends no severity, so DEBUG and
 * UNKNOWN lines come too (live only: the server never stores DEBUG);
 * Error+ keeps ERROR and CRITICAL; Critical, the highest level, keeps
 * CRITICAL alone.
 */
const severities: Record<MinLevel, string[] | undefined> = {
  all: undefined,
  info: ["INFO", "WARN", "ERROR", "CRITICAL"],
  warn: ["WARN", "ERROR", "CRITICAL"],
  err: ["ERROR", "CRITICAL"],
  critical: ["CRITICAL"],
};

/**
 * The minimum level a view starts at: WARN and up fleet-wide, where every
 * level together is far more than the stream sends; INFO and up for one
 * drone (its page).
 */
export const defaultLevel = (oneDrone: boolean): MinLevel => (oneDrone ? "info" : "warn");

/**
 * Reads the filters from URL search params, ignoring values it does not
 * know; a missing or unknown severity is level. The old name of All,
 * "debug" (links from before the rename), still reads.
 */
export function parseLogFilters(params: URLSearchParams, level: MinLevel = "info"): LogFilters {
  const raw = params.get("severity") ?? "";
  const severity = raw === "debug" ? "all" : raw;
  const source = params.get("source") ?? "";
  return {
    level: minLevels.some((m) => m.level === severity) ? (severity as MinLevel) : level,
    source: sources.some((s) => s.source === source) ? (source as SourceFilter) : "all",
    device: params.get("device") ?? "",
  };
}

/** Writes the filters into params, leaving other params alone and defaults (level, the view's minimum) out. */
export function writeLogFilters(params: URLSearchParams, f: LogFilters, level: MinLevel = "info"): URLSearchParams {
  const next = new URLSearchParams(params);
  const set = (key: string, value: string, unset: string) => (value === unset ? next.delete(key) : next.set(key, value));
  set("severity", f.level, level);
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

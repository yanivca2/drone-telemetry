import type { DroneState } from "./api";

export type Presence = DroneState["status"];

/** The drone list's filters, as kept in the URL (?status=online,offline&q=drn-00&has_alert=true&low_battery=true). */
export type FleetFilters = {
  /** Presences to show; empty shows all. */
  status: ReadonlySet<Presence>;
  /** Text the drone ID must contain, any case; "" shows all. */
  q: string;
  /** Show only drones with an open alert. */
  hasAlert: boolean;
  /** Show only drones whose battery is below the low-battery line. */
  lowBattery: boolean;
};

const presences: Presence[] = ["ONLINE", "OFFLINE", "UNKNOWN"];

/** The filters that show everything. */
export const noFilters: FleetFilters = { status: new Set(), q: "", hasAlert: false, lowBattery: false };

/** Reads the filters from URL search params, ignoring values it does not know. */
export function parseFilters(params: URLSearchParams): FleetFilters {
  const status = new Set<Presence>();
  for (const part of (params.get("status") ?? "").split(",")) {
    const p = part.trim().toUpperCase() as Presence;
    if (presences.includes(p)) status.add(p);
  }
  return { status, q: params.get("q") ?? "", hasAlert: params.get("has_alert") === "true", lowBattery: params.get("low_battery") === "true" };
}

/** Writes the filters into params, leaving other params alone and empty filters out. */
export function writeFilters(params: URLSearchParams, f: FleetFilters): URLSearchParams {
  const next = new URLSearchParams(params);
  const status = presences.filter((p) => f.status.has(p));
  if (status.length > 0) next.set("status", status.map((p) => p.toLowerCase()).join(","));
  else next.delete("status");
  if (f.q !== "") next.set("q", f.q);
  else next.delete("q");
  if (f.hasAlert) next.set("has_alert", "true");
  else next.delete("has_alert");
  if (f.lowBattery) next.set("low_battery", "true");
  else next.delete("low_battery");
  return next;
}

/** Whether the filters narrow the list at all, the ID text aside. */
export function hasFilter(f: FleetFilters): boolean {
  return f.status.size > 0 || f.hasAlert || f.lowBattery;
}

/** How a worst open-alert severity sorts: CRITICAL first, then WARN, then none. */
export function severityRank(s: DroneState["worst_severity"]): number {
  return s === "CRITICAL" ? 2 : s === "WARN" ? 1 : 0;
}

/**
 * The order of the drone list, the same as GET /api/drones: by worst
 * open-alert severity, then most open alerts, then ID.
 */
export function compareDrones(a: DroneState, b: DroneState): number {
  return severityRank(b.worst_severity) - severityRank(a.worst_severity) || b.open_alerts - a.open_alerts || byId(a, b);
}

const byId = (a: DroneState, b: DroneState) => (a.drone_id < b.drone_id ? -1 : a.drone_id > b.drone_id ? 1 : 0);

/** The battery level under which a drone counts as low on battery, when the server's rules do not say. */
export const DEFAULT_LOW_BATTERY_PCT = 20;

/**
 * The drones the filters keep, in the list's default order (compareDrones).
 * lowBatteryPct is the low-battery line: the server's low_battery rule's
 * threshold, when known.
 */
export function visibleDrones(drones: Iterable<DroneState>, f: FleetFilters, lowBatteryPct: number = DEFAULT_LOW_BATTERY_PCT): DroneState[] {
  const q = f.q.toLowerCase();
  const out: DroneState[] = [];
  for (const d of drones) {
    if (f.status.size > 0 && !f.status.has(d.status)) continue;
    if (q !== "" && !d.drone_id.toLowerCase().includes(q)) continue;
    if (f.hasAlert && d.open_alerts === 0) continue;
    if (f.lowBattery && !isLowBattery(d, lowBatteryPct)) continue;
    out.push(d);
  }
  return out.sort(compareDrones);
}

/** Whether a drone's battery reading is below the low-battery line. */
export function isLowBattery(d: DroneState, lowBatteryPct: number = DEFAULT_LOW_BATTERY_PCT): boolean {
  return d.battery_pct !== undefined && d.battery_pct < lowBatteryPct;
}

/** The table's sortable columns. */
export type SortKey = "drone" | "status" | "battery" | "temp" | "alert";
export type Sort = { key: SortKey; dir: "asc" | "desc" };

/** The table's order before anyone sorts it: the list's own, worst alerts first. */
export const defaultSort: Sort = { key: "alert", dir: "desc" };

const presenceRank: Record<Presence, number> = { ONLINE: 0, OFFLINE: 1, UNKNOWN: 2 };

/** A number compares as itself; a missing reading sorts last either way. */
const byNumber = (a: number | undefined, b: number | undefined, dir: Sort["dir"]) => {
  if (a === undefined || b === undefined) return a === undefined ? (b === undefined ? 0 : 1) : -1;
  return dir === "asc" ? a - b : b - a;
};

/**
 * drones sorted by sort; ties by ID. Ascending status is Online, Offline,
 * Unknown; ascending alert is the list's own order reversed. A missing
 * battery or temperature sorts last whichever way.
 */
export function sortDrones(drones: readonly DroneState[], sort: Sort): DroneState[] {
  const flip = sort.dir === "asc" ? 1 : -1;
  const comparators: Record<SortKey, (a: DroneState, b: DroneState) => number> = {
    drone: (a, b) => flip * byId(a, b),
    status: (a, b) => flip * (presenceRank[a.status] - presenceRank[b.status]) || byNumber(Date.parse(b.last_seen_at ?? ""), Date.parse(a.last_seen_at ?? ""), "asc"),
    battery: (a, b) => byNumber(a.battery_pct, b.battery_pct, sort.dir),
    temp: (a, b) => byNumber(a.motor_temp_c, b.motor_temp_c, sort.dir),
    alert: (a, b) => -flip * compareDrones(a, b),
  };
  const cmp = comparators[sort.key];
  return [...drones].sort((a, b) => cmp(a, b) || byId(a, b));
}

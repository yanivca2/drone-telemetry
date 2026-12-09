import type { DroneState } from "./api";

export type Presence = DroneState["status"];

/** The drone list's filters, as kept in the URL (?status=online,offline&q=drn-00&has_alert=true). */
export type FleetFilters = {
  /** Presences to show; empty shows all. */
  status: ReadonlySet<Presence>;
  /** Text the drone ID must contain, any case; "" shows all. */
  q: string;
  /** Show only drones with an open alert. */
  hasAlert: boolean;
};

const presences: Presence[] = ["ONLINE", "OFFLINE", "UNKNOWN"];

/** Reads the filters from URL search params, ignoring values it does not know. */
export function parseFilters(params: URLSearchParams): FleetFilters {
  const status = new Set<Presence>();
  for (const part of (params.get("status") ?? "").split(",")) {
    const p = part.trim().toUpperCase() as Presence;
    if (presences.includes(p)) status.add(p);
  }
  return { status, q: params.get("q") ?? "", hasAlert: params.get("has_alert") === "true" };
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
  return next;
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
  return (
    severityRank(b.worst_severity) - severityRank(a.worst_severity) ||
    b.open_alerts - a.open_alerts ||
    (a.drone_id < b.drone_id ? -1 : a.drone_id > b.drone_id ? 1 : 0)
  );
}

/** The drones the filters keep, sorted as the list shows them (compareDrones). */
export function visibleDrones(drones: Iterable<DroneState>, f: FleetFilters): DroneState[] {
  const q = f.q.toLowerCase();
  const out: DroneState[] = [];
  for (const d of drones) {
    if (f.status.size > 0 && !f.status.has(d.status)) continue;
    if (q !== "" && !d.drone_id.toLowerCase().includes(q)) continue;
    if (f.hasAlert && d.open_alerts === 0) continue;
    out.push(d);
  }
  return out.sort(compareDrones);
}

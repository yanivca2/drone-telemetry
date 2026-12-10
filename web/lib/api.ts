import { API_URL } from "./config";
import type { components, operations } from "./types";
import { mergeNewer } from "./versions";

export type FleetSummary = components["schemas"]["FleetSummary"];
export type DroneState = components["schemas"]["DroneState"];
export type DronePage = components["schemas"]["DronePage"];
export type DroneDetail = components["schemas"]["DroneDetail"];
export type Problem = components["schemas"]["Problem"];
export type DroneListQuery = NonNullable<operations["listDrones"]["parameters"]["query"]>;
export type LogPage = components["schemas"]["LogPage"];
export type LogQuery = NonNullable<operations["listLogs"]["parameters"]["query"]>;
export type Alert = components["schemas"]["Alert"];
export type AlertPage = components["schemas"]["AlertPage"];
export type AlertRule = components["schemas"]["AlertRule"];
export type AlertQuery = NonNullable<operations["listAlerts"]["parameters"]["query"]>;
export type Command = components["schemas"]["Command"];
export type CommandRequest = components["schemas"]["CommandRequest"];
export type CommandStatus = Command["status"];
export type TelemetryHistory = components["schemas"]["TelemetryHistory"];
export type HistoryQuery = operations["getTelemetryHistory"]["parameters"]["query"];
export type Metric = components["schemas"]["Metric"];

/**
 * The server's readiness, as /readyz answers it (outside the dashboard API,
 * so not in its OpenAPI): ready, degraded with its reasons (the database
 * cannot keep up, so stored data falls behind), or not ready (starting or
 * shutting down).
 */
export type ServerHealth = { status: "ready" | "degraded" | "not ready"; reasons?: string[] };

/** A request the server answered with an error: its RFC 9457 problem. */
export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly problem: Problem,
  ) {
    super(problem.detail ?? problem.title);
    this.name = "ApiError";
  }
}

/** A typed client for the server's dashboard API (internal/api/openapi.json). */
export class ApiClient {
  constructor(private readonly baseUrl: string = API_URL) {}

  /** The fleet's counts. */
  fleetSummary(signal?: AbortSignal): Promise<FleetSummary> {
    return this.get("/api/fleet/summary", {}, signal);
  }

  /** One page of the drone list. */
  drones(query: DroneListQuery = {}, signal?: AbortSignal): Promise<DronePage> {
    return this.get("/api/drones", query, signal);
  }

  /**
   * Every drone matching query, following the cursor through all pages. The
   * cursor is a position in the list's order, so a drone whose alerts change
   * between pages can come twice (kept once: its newer version) or not at
   * all (the fleet stream brings it).
   */
  async allDrones(query: Omit<DroneListQuery, "cursor"> = {}, signal?: AbortSignal): Promise<DroneState[]> {
    let drones = new Map<string, DroneState>();
    let cursor: string | undefined;
    do {
      const page = await this.drones({ ...query, cursor }, signal);
      drones = mergeNewer(drones, page.drones, (d) => d.drone_id);
      cursor = page.next_cursor ?? undefined;
    } while (cursor);
    return [...drones.values()];
  }

  /** One drone's latest state and open alerts. */
  drone(id: string, signal?: AbortSignal): Promise<DroneDetail> {
    return this.get(`/api/drones/${encodeURIComponent(id)}`, {}, signal);
  }

  /** The alert feed: open alerts (default), or resolved ones a page at a time. */
  alerts(query: AlertQuery = {}, signal?: AbortSignal): Promise<AlertPage> {
    return this.get("/api/alerts", query, signal);
  }

  /** Acknowledges an open alert; also answers 200 if it was already. */
  acknowledge(id: string, signal?: AbortSignal): Promise<Alert> {
    return this.request("POST", `/api/alerts/${encodeURIComponent(id)}/ack`, {}, signal);
  }

  /** The alert rules the server loaded. */
  async alertRules(signal?: AbortSignal): Promise<AlertRule[]> {
    return (await this.get<{ rules: AlertRule[] }>("/api/alert-rules", {}, signal)).rules;
  }

  /**
   * Sends a command to a drone; the server answers at once with it Pending.
   * key is the Idempotency-Key: a retry with the same key returns the first
   * command instead of sending another.
   */
  sendCommand(droneId: string, command: CommandRequest, key: string, signal?: AbortSignal): Promise<Command> {
    return this.request("POST", `/api/drones/${encodeURIComponent(droneId)}/commands`, {}, signal, {
      body: command,
      headers: { "Idempotency-Key": key },
    });
  }

  /** A drone's newest commands, newest first. */
  async droneCommands(droneId: string, limit = 20, signal?: AbortSignal): Promise<Command[]> {
    return (await this.get<{ commands: Command[] }>(`/api/drones/${encodeURIComponent(droneId)}/commands`, { limit }, signal)).commands;
  }

  /** One metric of one drone over a time range, bucketed by the server (at most 500 points). */
  telemetryHistory(droneId: string, query: HistoryQuery, signal?: AbortSignal): Promise<TelemetryHistory> {
    return this.get(`/api/drones/${encodeURIComponent(droneId)}/telemetry`, query, signal);
  }

  /** Stored log lines (INFO and up), newest first. */
  logs(query: LogQuery = {}, signal?: AbortSignal): Promise<LogPage> {
    return this.get("/api/logs", query, signal);
  }

  /**
   * The server's readiness. Answered 200 or 503 alike, with its status in
   * the body; anything else (no answer, another status, no such body) throws.
   */
  async health(signal?: AbortSignal): Promise<ServerHealth> {
    const res = await fetch(new URL("/readyz", this.baseUrl), { signal, headers: { Accept: "application/json" }, cache: "no-store" });
    if (res.status !== 200 && res.status !== 503) throw new ApiError(res.status, await problemOf(res));
    const body = (await res.json()) as Partial<ServerHealth>;
    if (body.status !== "ready" && body.status !== "degraded" && body.status !== "not ready") {
      throw new Error(`/readyz answered an unknown status: ${String(body.status)}`);
    }
    const reasons = Array.isArray(body.reasons) ? body.reasons.filter((r): r is string => typeof r === "string") : undefined;
    return { status: body.status, reasons };
  }

  private get<T>(path: string, query: Record<string, string | number | boolean | undefined>, signal?: AbortSignal): Promise<T> {
    return this.request("GET", path, query, signal);
  }

  private async request<T>(
    method: "GET" | "POST",
    path: string,
    query: Record<string, string | number | boolean | undefined>,
    signal?: AbortSignal,
    send?: { body: unknown; headers?: Record<string, string> },
  ): Promise<T> {
    const url = new URL(path, this.baseUrl);
    for (const [key, value] of Object.entries(query)) {
      if (value !== undefined && value !== "") url.searchParams.set(key, String(value));
    }
    const headers: Record<string, string> = { Accept: "application/json", ...send?.headers };
    if (send) headers["Content-Type"] = "application/json";
    const res = await fetch(url, { method, signal, headers, body: send ? JSON.stringify(send.body) : undefined });
    if (!res.ok) throw new ApiError(res.status, await problemOf(res));
    return (await res.json()) as T;
  }
}

/** The problem in an error response, or one made up from its status. */
async function problemOf(res: Response): Promise<Problem> {
  if (res.headers.get("Content-Type")?.includes("json")) {
    try {
      return (await res.json()) as Problem;
    } catch {
      // not the JSON it claimed to be: fall through
    }
  }
  return { type: "about:blank", title: res.statusText || `HTTP ${res.status}`, status: res.status };
}

/** The app's client. */
export const api = new ApiClient();

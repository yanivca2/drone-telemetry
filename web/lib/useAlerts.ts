"use client";

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { toast } from "sonner";

import { type Alert, type AlertRule, ApiError, api } from "./api";
import { ALERT_FADE_MS } from "./config";
import { severityRank } from "./fleetFilters";
import { useLiveStream } from "./liveSocket";
import type { AlertEvent } from "./messages";
import { nextFrame } from "./useFleet";
import { isNewer } from "./versions";

/** Query keys of the alert feed's snapshots. */
const alertKeys = {
  open: ["alerts", "open"] as const,
  rules: ["alerts", "rules"] as const,
};

/** An alert in the feed, with when the client last saw it change. */
export type FeedAlert = Alert & {
  /** Client time (ms) a stream event last changed it; unset for snapshot copies. */
  seenAt?: number;
  /** Client time (ms) a resolved alert leaves the feed, having faded out. */
  leaveAt?: number;
};

export type Feed = ReadonlyMap<string, FeedAlert>;

/** An alert's version; one unchanged since the server started has none, and is oldest. */
const versionOf = (a: Alert) => a.version ?? "";

/** Whether incoming should replace have: it is newer, or there is nothing yet. */
const replaces = (incoming: Alert, have: Alert | undefined) => !have || isNewer(versionOf(incoming), versionOf(have));

/**
 * Applies stream events to feed, in order, at client time now: a replaced
 * alert leaves at once (it was merged into another), a resolved one stays
 * fadeMs to fade out, the rest are kept if newer. Returns feed itself when
 * nothing changed.
 */
export function applyEvents(feed: Feed | undefined, events: AlertEvent[], now: number, fadeMs: number): Map<string, FeedAlert> {
  let next: Map<string, FeedAlert> | undefined;
  for (const alert of events) {
    const { event } = alert;
    const have = (next ?? feed)?.get(alert.alert_id);
    if (event === "replaced") {
      if (!have) continue;
      next ??= new Map(feed);
      next.delete(alert.alert_id);
      continue;
    }
    if (!replaces(alert, have)) continue;
    next ??= new Map(feed);
    next.set(alert.alert_id, { ...alert, seenAt: now, leaveAt: alert.status === "RESOLVED" ? now + fadeMs : undefined });
  }
  return next ?? (feed as Map<string, FeedAlert> | undefined) ?? new Map();
}

/**
 * Merges a snapshot of the open alerts into feed. The snapshot says which
 * alerts are open, except for what changed after the request went out
 * (fetchedAt, client time): those stream events are newer, and kept, and an
 * alert replaced since (replaced: ID → client time seen) stays out though
 * the snapshot still lists it. A resolved alert fading out stays until it
 * leaves. Of two copies of one alert the newer version wins.
 */
export function mergeSnapshot(
  feed: Feed | undefined,
  snapshot: Alert[],
  fetchedAt: number,
  replaced: ReadonlyMap<string, number> = new Map(),
): Map<string, FeedAlert> {
  const next = new Map<string, FeedAlert>();
  for (const a of snapshot) {
    if ((replaced.get(a.alert_id) ?? -Infinity) >= fetchedAt) continue;
    const have = feed?.get(a.alert_id);
    next.set(a.alert_id, have && !replaces(a, have) ? have : a);
  }
  for (const [id, have] of feed ?? []) {
    if (!next.has(id) && ((have.seenAt ?? 0) >= fetchedAt || have.leaveAt !== undefined)) next.set(id, have);
  }
  return next;
}

/**
 * How many of the feed's alerts are open (Active or Acknowledged; a
 * resolved one fading out is not), and how many of those are critical and
 * warning. Undefined while the feed loads. The dashboard's KPI card, its
 * breakdown and the alert panel all count this way, so they agree.
 */
export function countOpen(alerts: readonly Alert[] | undefined): { open: number; critical: number; warning: number } | undefined {
  if (!alerts) return undefined;
  let open = 0;
  let critical = 0;
  for (const a of alerts) {
    if (a.status === "RESOLVED") continue;
    open++;
    if (a.severity === "CRITICAL") critical++;
  }
  return { open, critical, warning: open - critical };
}

/** The feed's order: most severe first, then newest opened, then ID. */
export function compareAlerts(a: Alert, b: Alert): number {
  return severityRank(b.severity) - severityRank(a.severity) || b.opened_at.localeCompare(a.opened_at) || a.alert_id.localeCompare(b.alert_id);
}

/**
 * The alert feed, live: a REST snapshot of the open alerts kept up to date
 * by the alerts stream, as useFleet does for the drones: events before the
 * first snapshot are buffered, later ones reach the cache once per animation
 * frame; a resync, gap or reconnect reloads it, and so does showing the view
 * again. Acknowledging is optimistic: the card shows Acknowledged at once,
 * and goes back with a toast if the server refuses (web dashboard design,
 * "Optimistic feedback").
 */
export function useAlerts(fadeMs: number = ALERT_FADE_MS) {
  const qc = useQueryClient();
  const buffer = useRef<AlertEvent[]>([]);
  // Alerts replaced (merged into another), by client time seen, so a
  // snapshot asked for before that does not bring them back.
  const replaced = useRef(new Map<string, number>());

  const feed = useQuery({
    queryKey: alertKeys.open,
    queryFn: async ({ signal }) => {
      const fetchedAt = Date.now();
      const page = await api.alerts({}, signal);
      const merged = mergeSnapshot(qc.getQueryData<Feed>(alertKeys.open), page.alerts, fetchedAt, replaced.current);
      for (const [id, at] of replaced.current) if (at < fetchedAt) replaced.current.delete(id);
      const buffered = buffer.current;
      buffer.current = [];
      return applyEvents(merged, buffered, Date.now(), fadeMs);
    },
  });
  const rules = useQuery({ queryKey: alertKeys.rules, queryFn: ({ signal }) => api.alertRules(signal), staleTime: Infinity });

  // Shown again after being hidden (Activity), the view was not subscribed
  // meanwhile: reload. On the first mount there is nothing to reload yet.
  useEffect(() => {
    if (qc.getQueryData(alertKeys.open) !== undefined) void qc.invalidateQueries({ queryKey: alertKeys.open });
  }, [qc]);

  // New alerts, for the live region: each one is a log entry of its own.
  const [announcements, setAnnouncements] = useState<Announcement[]>([]);
  const announced = useRef(0);

  // Events reach the cache once per animation frame.
  const frame = useRef<{ pending: AlertEvent[]; scheduled: boolean }>({ pending: [], scheduled: false });
  const flush = () => {
    const f = frame.current;
    f.scheduled = false;
    if (f.pending.length === 0) return;
    const events = f.pending;
    f.pending = [];
    qc.setQueryData<Feed>(alertKeys.open, (old) => applyEvents(old, events, Date.now(), fadeMs));
    const opened = events.filter((e) => e.event === "opened");
    if (opened.length > 0) {
      setAnnouncements((list) =>
        [
          ...list,
          ...opened.map((e) => ({
            id: ++announced.current,
            droneId: e.drone_id,
            text: `New ${e.severity === "CRITICAL" ? "critical" : "warning"} alert: ${e.drone_id}, ${ruleLabel(e.rule)}`,
          })),
        ].slice(-maxAnnouncements),
      );
    }
  };
  useEffect(() => () => void (frame.current.pending = []), []);

  useLiveStream("alerts", undefined, {
    onEvent: (raw) => {
      const e = raw as AlertEvent;
      if (e.event === "replaced") replaced.current.set(e.alert_id, Date.now());
      if (qc.getQueryData(alertKeys.open) === undefined) {
        buffer.current.push(e); // no snapshot yet
        return;
      }
      const f = frame.current;
      f.pending.push(e);
      if (!f.scheduled) {
        f.scheduled = true;
        nextFrame(flush);
      }
    },
    onResync: () => void qc.invalidateQueries({ queryKey: alertKeys.open }),
  });

  // Resolved alerts leave once faded out. Each firing arms the next, even
  // if a clock step left nothing due yet.
  const [tick, setTick] = useState(0);
  const nextLeave = useMemo(() => {
    let at = Infinity;
    for (const a of feed.data?.values() ?? []) if (a.leaveAt !== undefined) at = Math.min(at, a.leaveAt);
    return at;
  }, [feed.data]);
  useEffect(() => {
    if (nextLeave === Infinity) return;
    const timer = setTimeout(
      () => {
        qc.setQueryData<Feed>(alertKeys.open, (old) => {
          const now = Date.now();
          let next: Map<string, FeedAlert> | undefined;
          for (const [id, a] of old ?? []) {
            if (a.leaveAt !== undefined && a.leaveAt <= now) {
              next ??= new Map(old);
              next.delete(id);
            }
          }
          return next ?? old;
        });
        setTick((t) => t + 1);
      },
      Math.max(0, nextLeave - Date.now()),
    );
    return () => clearTimeout(timer);
  }, [nextLeave, tick, qc]);

  // Acknowledgements on their way: shown as Acknowledged until the server answers.
  const [pending, setPending] = useState<ReadonlySet<string>>(new Set());
  // A toast's Retry calls the latest acknowledge.
  const retry = useRef<(alert: Alert) => Promise<boolean>>(async () => false);
  /** Acknowledges one alert; true if the server took it. A refusal gets its toast here. */
  const ack = useCallback(
    async (alert: Alert): Promise<boolean> => {
      const id = alert.alert_id;
      setPending((p) => new Set(p).add(id));
      try {
        const acked = await api.acknowledge(id);
        // Kept only while the alert is in the feed: one that left meanwhile stays gone.
        qc.setQueryData<Feed>(alertKeys.open, (old) => {
          const have = old?.get(id);
          return old && have && replaces(acked, have) ? new Map(old).set(id, { ...have, ...acked }) : (old ?? new Map());
        });
        return true;
      } catch (err) {
        if (err instanceof ApiError && err.status === 409) {
          toast("Already resolved", { description: `${alert.drone_id}: ${ruleLabel(alert.rule)}` });
          void qc.invalidateQueries({ queryKey: alertKeys.open });
        } else {
          toast.error(`Could not acknowledge ${alert.drone_id}: ${ruleLabel(alert.rule)}`, {
            description: err instanceof Error ? err.message : undefined,
            action: { label: "Retry", onClick: () => void retry.current(alert) },
          });
        }
        return false;
      } finally {
        setPending((p) => {
          const next = new Set(p);
          next.delete(id);
          return next;
        });
      }
    },
    [qc],
  );
  /** Acknowledges one alert, with a toast once the server has it. The API has no undo, so the toast offers none. */
  const acknowledge = useCallback(
    async (alert: Alert): Promise<boolean> => {
      const ok = await ack(alert);
      if (ok) toast("Alert acknowledged", { description: `${alert.drone_id} ${ruleLabel(alert.rule)}` });
      return ok;
    },
    [ack],
  );
  /** Acknowledges several alerts at once, with one toast for those the server took; returns how many. */
  const acknowledgeAll = useCallback(
    async (alerts: readonly Alert[]): Promise<number> => {
      const done = (await Promise.all(alerts.map(ack))).filter(Boolean).length;
      if (done > 0) toast(done === 1 ? "Alert acknowledged" : `${done.toLocaleString("en-US")} alerts acknowledged`, { description: done === 1 ? `${alerts[0].drone_id} ${ruleLabel(alerts[0].rule)}` : undefined });
      return done;
    },
    [ack],
  );
  useEffect(() => {
    retry.current = acknowledge;
  }, [acknowledge]);

  const alerts = useMemo(() => (feed.data ? [...feed.data.values()].sort(compareAlerts) : undefined), [feed.data]);
  const refetch = useCallback(() => void qc.invalidateQueries({ queryKey: alertKeys.open }), [qc]);
  const { refetch: refetchRulesQuery } = rules;
  const refetchRules = useCallback(() => void refetchRulesQuery(), [refetchRulesQuery]);
  return { alerts, rules: rules.data, rulesError: rules.error, refetchRules, error: feed.error, refetch, pending, acknowledge, acknowledgeAll, announcements };
}

/** A new alert, for a live region: its drone, and words to announce. */
export type Announcement = { id: number; droneId: string; text: string };

/** How many announcements the live region keeps. */
const maxAnnouncements = 5;

/** A rule ID as words: "motor_overheat" → "motor overheat". */
export function ruleLabel(rule: string): string {
  return rule.replaceAll("_", " ");
}

/** The rules the server ships, as the dashboard names them: in full, and short for a badge. */
const alertTypes: Record<string, { name: string; short: string }> = {
  motor_overheat: { name: "Motor overheat", short: "Overheat" },
  low_battery: { name: "Low battery", short: "Low battery" },
  weak_signal: { name: "Weak signal", short: "Weak signal" },
};

/** A rule as an alert type's name: "Motor overheat"; an unknown rule's ID as capitalised words. */
export function alertTypeName(rule: string): string {
  const words = ruleLabel(rule);
  return alertTypes[rule]?.name ?? words.charAt(0).toUpperCase() + words.slice(1);
}

/** A rule as a short alert type for a badge: "Overheat". */
export function alertTypeShort(rule: string): string {
  return alertTypes[rule]?.short ?? alertTypeName(rule);
}

const units: Record<AlertRule["metric"], string> = { battery_pct: "%", motor_temp_c: " °C", signal_dbm: " dBm" };

/** A reading of rule's metric with its unit, such as "92.4 °C"; without the rules, the number alone. */
export function formatReading(value: number, rule: string, rules: AlertRule[] | undefined): string {
  const metric = rules?.find((r) => r.id === rule)?.metric;
  return `${value.toFixed(1)}${metric ? units[metric] : ""}`;
}

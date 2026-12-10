"use client";

import { Check, ChevronRight } from "lucide-react";
import Link from "next/link";
import { memo, useMemo, useState } from "react";

import { SeverityBadge } from "@/components/common/SeverityBadge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import type { Alert, AlertRule } from "@/lib/api";
import { ALERT_AGE_WARN_MS, ALERT_FADE_MS, ALERT_GROUP_ROWS } from "@/lib/config";
import { severityRank } from "@/lib/fleetFilters";
import { agoShort } from "@/lib/time";
import { type FeedAlert, alertTypeName, compareAlerts, formatReading, ruleLabel, useAlerts } from "@/lib/useAlerts";
import { useNow } from "@/lib/useNow";
import { cn } from "@/lib/utils";

const n = (x: number) => x.toLocaleString("en-US");

/**
 * The alert panel (web dashboard design, "Fleet Dashboard"), live, on its
 * own subscription. The dashboard itself shares the feed with the drone
 * table through AlertFeedView; this wrapper is for a page that wants the
 * panel alone.
 */
export function AlertFeed({ fadeMs = ALERT_FADE_MS }: { fadeMs?: number }) {
  const f = useAlerts(fadeMs);
  return (
    <AlertFeedView
      alerts={f.alerts}
      rules={f.rules}
      error={f.error}
      onRetry={f.refetch}
      pending={f.pending}
      onAcknowledge={f.acknowledge}
      onAcknowledgeAll={f.acknowledgeAll}
      announcements={f.announcements}
      fadeMs={fadeMs}
    />
  );
}

export type AlertFeedViewProps = {
  /** The feed's alerts; undefined while they load. */
  alerts: FeedAlert[] | undefined;
  rules: AlertRule[] | undefined;
  /** The last load's error, if it failed. */
  error: Error | null;
  onRetry: () => void;
  /** Alerts whose acknowledgement is on its way. */
  pending: ReadonlySet<string>;
  /** Acknowledges one alert; resolves true once the server has it. */
  onAcknowledge: (alert: Alert) => Promise<boolean>;
  /** Acknowledges several at once; resolves to how many the server took. */
  onAcknowledgeAll: (alerts: readonly Alert[]) => Promise<number>;
  /** New alerts, for the live region, oldest first. */
  announcements: { id: number; text: string }[];
  fadeMs: number;
  /** Rows a group shows before "Show N more". */
  groupRows?: number;
  /** An alert older than this shows its age amber. */
  ageWarnMs?: number;
};

/** How the panel orders its groups and rows. */
export type AlertSort = "severity" | "age";

/** One alert type's open alerts. */
export type AlertGroup = { rule: string; name: string; severity: Alert["severity"]; alerts: FeedAlert[] };

/**
 * alerts grouped by type. By severity: the most severe types first, then
 * the most alerts, rows newest first. By age: the type with the oldest
 * alert first, rows oldest first.
 */
export function groupAlerts(alerts: readonly FeedAlert[], sort: AlertSort): AlertGroup[] {
  const groups = new Map<string, AlertGroup>();
  for (const a of alerts) {
    const g = groups.get(a.rule) ?? { rule: a.rule, name: alertTypeName(a.rule), severity: a.severity, alerts: [] };
    if (severityRank(a.severity) > severityRank(g.severity)) g.severity = a.severity;
    g.alerts.push(a);
    groups.set(a.rule, g);
  }
  const oldest = (g: AlertGroup) => Math.min(...g.alerts.map((a) => Date.parse(a.opened_at)));
  const out = [...groups.values()];
  for (const g of out) g.alerts.sort(sort === "severity" ? compareAlerts : (a, b) => a.opened_at.localeCompare(b.opened_at) || a.alert_id.localeCompare(b.alert_id));
  return out.sort(
    sort === "severity"
      ? (a, b) => severityRank(b.severity) - severityRank(a.severity) || b.alerts.length - a.alerts.length || a.name.localeCompare(b.name)
      : (a, b) => oldest(a) - oldest(b) || a.name.localeCompare(b.name),
  );
}

/**
 * Open alerts grouped by type, each group collapsible with an "Ack all"
 * button; one compact row per alert with a checkbox for bulk
 * acknowledging, the drone, its current value (and the peak when that
 * differs), its age (amber past ageWarnMs) and an acknowledge button. Each
 * group shows groupRows rows, then "Show N more". Selecting rows brings up
 * a bar that acknowledges them together. A resolved alert fades out.
 */
export function AlertFeedView({ alerts, rules, error, onRetry, pending, onAcknowledge, onAcknowledgeAll, announcements, fadeMs, groupRows = ALERT_GROUP_ROWS, ageWarnMs = ALERT_AGE_WARN_MS }: AlertFeedViewProps) {
  const [sort, setSort] = useState<AlertSort>("severity");
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(new Set());
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set());
  const open = alerts?.filter((a) => a.status !== "RESOLVED").length ?? 0;
  const groups = useMemo(() => (alerts ? groupAlerts(alerts, sort) : []), [alerts, sort]);
  // Only Active alerts still in the feed stay selected.
  const active = useMemo(() => new Map((alerts ?? []).filter((a) => a.status === "ACTIVE" && !pending.has(a.alert_id)).map((a) => [a.alert_id, a])), [alerts, pending]);
  const selected = [...picked].filter((id) => active.has(id));
  const toggle = (id: string, on: boolean) =>
    setPicked((p) => {
      const next = new Set(p);
      if (on) next.add(id);
      else next.delete(id);
      return next;
    });
  const ackAll = async (list: readonly Alert[]) => {
    await onAcknowledgeAll(list);
    setPicked(new Set());
  };

  return (
    <section aria-labelledby="alerts-heading" className="relative flex min-w-0 flex-col overflow-hidden rounded-xl border bg-card text-card-foreground shadow-sm">
      <div className="flex items-center gap-2 py-3 pr-3 pl-4">
        <h2 id="alerts-heading" className="text-[15px] font-semibold">
          Alerts
        </h2>
        <span className="flex-1 text-[13px] text-muted-foreground tabular-nums">{alerts && `${n(open)} open`}</span>
        <Select value={sort} onValueChange={(v) => setSort(v as AlertSort)}>
          <SelectTrigger size="sm" aria-label="Sort alerts" className="h-8 text-xs">
            <SelectValue />
          </SelectTrigger>
          <SelectContent align="end">
            <SelectItem value="severity">Severity</SelectItem>
            <SelectItem value="age">Age</SelectItem>
          </SelectContent>
        </Select>
      </div>
      <div role="log" aria-label="New alerts" aria-live="polite" aria-relevant="additions" className="sr-only">
        {announcements.map((a) => (
          <p key={a.id}>{a.text}</p>
        ))}
      </div>
      {error && alerts && (
        <p role="alert" className="flex items-center justify-between gap-2 border-t px-4 py-2 text-sm text-status-critical">
          Could not refresh the alerts
          <Button size="sm" variant="outline" onClick={onRetry}>
            Retry
          </Button>
        </p>
      )}
      {error && !alerts ? (
        <div role="alert" className="flex flex-col items-start gap-2 border-t p-4 text-sm text-status-critical">
          Could not load the alerts: {error.message}
          <Button size="sm" variant="outline" onClick={onRetry}>
            Retry
          </Button>
        </div>
      ) : !alerts ? (
        <div role="status" aria-busy="true" aria-label="Loading alerts" className="flex flex-col gap-2 border-t p-4">
          {[0, 1, 2].map((i) => (
            <Skeleton key={i} className="h-10" />
          ))}
        </div>
      ) : alerts.length === 0 ? (
        <p className="border-t p-6 text-center text-sm text-muted-foreground">No open alerts</p>
      ) : (
        <ul aria-label="Open alerts" className={cn("flex flex-col", selected.length > 0 && "pb-12")}>
          {groups.map((g) => (
            <Group
              key={g.rule}
              group={g}
              rules={rules}
              rows={expanded.has(g.rule) ? Infinity : groupRows}
              onShowAll={() => setExpanded((e) => new Set(e).add(g.rule))}
              pending={pending}
              picked={picked}
              onPick={toggle}
              onAcknowledge={onAcknowledge}
              onAcknowledgeAll={ackAll}
              fadeMs={fadeMs}
              ageWarnMs={ageWarnMs}
            />
          ))}
        </ul>
      )}
      {selected.length > 0 && (
        <div className="absolute inset-x-0 bottom-0 flex h-12 items-center gap-2 border-t bg-foreground px-3.5 text-[13px] text-background">
          <span className="flex-1">{`${n(selected.length)} selected`}</span>
          <Button size="sm" variant="secondary" className="h-7 bg-background text-foreground hover:bg-background/90" onClick={() => void ackAll(selected.map((id) => active.get(id)!))}>
            {`Acknowledge ${n(selected.length)}`}
          </Button>
        </div>
      )}
    </section>
  );
}

/** One alert type's group: a collapsible header with its severity, name, count and "Ack all", then its rows. */
function Group({
  group: g,
  rules,
  rows,
  onShowAll,
  pending,
  picked,
  onPick,
  onAcknowledge,
  onAcknowledgeAll,
  fadeMs,
  ageWarnMs,
}: {
  group: AlertGroup;
  rules: AlertRule[] | undefined;
  rows: number;
  onShowAll: () => void;
  pending: ReadonlySet<string>;
  picked: ReadonlySet<string>;
  onPick: (id: string, on: boolean) => void;
  onAcknowledge: (alert: Alert) => Promise<boolean>;
  onAcknowledgeAll: (alerts: readonly Alert[]) => Promise<void>;
  fadeMs: number;
  ageWarnMs: number;
}) {
  const [open, setOpen] = useState(true);
  const activeOnes = g.alerts.filter((a) => a.status === "ACTIVE" && !pending.has(a.alert_id));
  const shown = g.alerts.slice(0, rows);
  const more = g.alerts.length - shown.length;
  return (
    <li>
      <Collapsible open={open} onOpenChange={setOpen}>
        <div className="flex min-h-[44px] items-center gap-2 border-t bg-muted/40 py-1.5 pr-2 pl-2.5 md:min-h-10 md:pr-3.5">
          <CollapsibleTrigger asChild>
            {/* One text node names the group ("Motor overheat 2 alerts"), so every reader hears the same thing. */}
            <button type="button" aria-label={`${g.name} ${n(g.alerts.length)} ${g.alerts.length === 1 ? "alert" : "alerts"}`} className="flex size-9 shrink-0 items-center justify-center rounded-md focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-none">
              <ChevronRight aria-hidden="true" className={cn("size-3.5 text-muted-foreground transition-transform", open && "rotate-90")} />
            </button>
          </CollapsibleTrigger>
          <SeverityBadge severity={g.severity} />
          <span className="min-w-0 flex-1 truncate text-[13px] font-semibold md:text-sm">
            {g.name} <span className="font-normal text-muted-foreground tabular-nums">{n(g.alerts.length)}</span>
          </span>
          {activeOnes.length > 0 && (
            <Button size="sm" variant="outline" className="h-11 text-xs md:h-7" aria-label={`Ack all ${g.name.toLowerCase()} alerts`} onClick={() => void onAcknowledgeAll(activeOnes)}>
              Ack all
            </Button>
          )}
        </div>
        <CollapsibleContent>
          <ul aria-label={`${g.name} alerts`}>
            {shown.map((a) => (
              <AlertRow
                key={a.alert_id}
                alert={a}
                rules={rules}
                acking={pending.has(a.alert_id)}
                picked={picked.has(a.alert_id)}
                onPick={onPick}
                onAcknowledge={onAcknowledge}
                fadeMs={fadeMs}
                ageWarnMs={ageWarnMs}
              />
            ))}
          </ul>
          {more > 0 && (
            <div className="border-t">
              <Button variant="ghost" size="sm" onClick={onShowAll} className="h-11 w-full justify-start rounded-none px-3.5 text-[13px] text-muted-foreground md:h-9 md:w-auto">
                {`Show ${n(more)} more`}
              </Button>
            </div>
          )}
        </CollapsibleContent>
      </Collapsible>
    </li>
  );
}

/** One alert's row; memoised, so a change to one alert re-renders only its row. */
const AlertRow = memo(function AlertRow({
  alert: a,
  rules,
  acking,
  picked,
  onPick,
  onAcknowledge,
  fadeMs,
  ageWarnMs,
}: {
  alert: FeedAlert;
  rules: AlertRule[] | undefined;
  acking: boolean;
  picked: boolean;
  onPick: (id: string, on: boolean) => void;
  onAcknowledge: (alert: Alert) => Promise<boolean>;
  fadeMs: number;
  ageWarnMs: number;
}) {
  // An acknowledgement on its way shows at once, but never hides a resolve.
  const status = acking && a.status === "ACTIVE" ? "ACKNOWLEDGED" : a.status;
  const resolved = status === "RESOLVED";
  const label = `${a.drone_id} ${ruleLabel(a.rule)}`;
  const now = formatReading(a.last_value, a.rule, rules);
  const peak = a.peak_value !== a.last_value ? a.peak_value.toFixed(1) : undefined;
  return (
    <li
      aria-label={label}
      data-status={status}
      className={cn("flex min-h-14 items-center gap-2.5 border-t py-1 pr-1 pl-3.5 text-sm md:min-h-10 md:text-[13px]", resolved && "pointer-events-none")}
      style={resolved ? { animation: `alert-fade ${fadeMs}ms linear forwards` } : undefined}
    >
      {status === "ACTIVE" ? (
        <Checkbox aria-label={`Select ${label}`} checked={picked} onCheckedChange={(on) => onPick(a.alert_id, on === true)} className="hidden md:inline-flex" />
      ) : (
        <span className="hidden size-4 md:inline-block" />
      )}
      <Link href={`/drones/${encodeURIComponent(a.drone_id)}`} className="w-[4.5rem] shrink-0 rounded font-mono text-[13px] font-medium underline-offset-4 hover:underline focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-none">
        {a.drone_id}
      </Link>
      <span className={cn("min-w-0 flex-1 truncate tabular-nums", a.severity === "CRITICAL" ? "text-status-critical" : "text-status-warning")}>
        {now}
        {peak && <span className="text-muted-foreground"> · peak {peak}</span>}
      </span>
      <Age at={a.opened_at} warnMs={ageWarnMs} />
      {status === "ACTIVE" ? (
        <Tooltip>
          <TooltipTrigger asChild>
            <Button size="icon-sm" variant="outline" className="size-11 border-0 shadow-none md:size-7 md:border md:shadow-xs" aria-label={`Acknowledge ${label}`} onClick={() => void onAcknowledge(a)}>
              <Check aria-hidden="true" />
            </Button>
          </TooltipTrigger>
          <TooltipContent>Acknowledge</TooltipContent>
        </Tooltip>
      ) : (
        <span className={cn("w-11 text-center text-xs md:w-auto md:px-1", resolved ? "text-status-nominal" : "text-muted-foreground")}>
          {resolved ? "Resolved" : "Acked"}
          {!resolved && <span className="sr-only">: acknowledged</span>}
        </span>
      )}
    </li>
  );
});

/** How long the alert has been open, amber past warnMs, kept current by its own clock. */
function Age({ at, warnMs }: { at: string; warnMs: number }) {
  const now = useNow();
  const late = now - Date.parse(at) > warnMs;
  return (
    <span data-late={late || undefined} className={cn("shrink-0 text-xs tabular-nums", late ? "text-status-warning" : "text-muted-foreground")}>
      {agoShort(at, now)}
      {late && <span className="sr-only">, waiting</span>}
    </span>
  );
}

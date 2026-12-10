"use client";

import { ArrowDown, ArrowUp, ArrowUpDown, ChevronRight, Columns3, Search, X } from "lucide-react";
import Link from "next/link";
import { useRouter } from "next/navigation";
import { memo, useState } from "react";

import { AlertTypeBadge } from "@/components/common/AlertTypeBadge";
import { BatteryBar } from "@/components/common/BatteryBar";
import { StatusDot, presenceLabel } from "@/components/common/StatusDot";
import { ThresholdValue } from "@/components/common/ThresholdValue";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuCheckboxItem, DropdownMenuContent, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import { TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import type { Alert, AlertRule, DroneState } from "@/lib/api";
import { TABLE_PAGE_SIZE } from "@/lib/config";
import { type FleetFilters, type Sort, type SortKey, defaultSort, sortDrones } from "@/lib/fleetFilters";
import { thresholdsFor } from "@/lib/thresholds";
import { agoShort } from "@/lib/time";
import { useNow } from "@/lib/useNow";
import { cn } from "@/lib/utils";

const n = (x: number) => x.toLocaleString("en-US");

/** The columns a user can hide; Drone and the row arrow always show. */
type Column = "status" | "battery" | "temp" | "alert";
const columns: { id: Column; label: string; sort: SortKey; align?: "right" }[] = [
  { id: "status", label: "Status", sort: "status" },
  { id: "battery", label: "Battery %", sort: "battery" },
  { id: "temp", label: "Motor °C", sort: "temp", align: "right" },
  { id: "alert", label: "Alert", sort: "alert" },
];

export type DroneTableProps = {
  /** The drones the filters keep, in any order. */
  drones: readonly DroneState[];
  /** How many drones the fleet has, for "36 of 1,010"; undefined until known. */
  total: number | undefined;
  /** Each drone's open alerts, worst first, for the Alert column; undefined until the feed loads. */
  alertsByDrone: ReadonlyMap<string, readonly Alert[]> | undefined;
  rules: AlertRule[] | undefined;
  filters: FleetFilters;
  /** Changes the filters (the badges' × and the ID text). */
  onFilter: (change: Partial<FleetFilters>) => void;
  /** The ID filter box's text (it follows the keyboard; the URL follows later). */
  idText: string;
  onIdText: (text: string) => void;
  pageSize?: number;
};

/** The active filters as words for their removable badges. */
export function filterBadges(f: FleetFilters): { key: keyof FleetFilters; label: string }[] {
  const out: { key: keyof FleetFilters; label: string }[] = [];
  if (f.status.size > 0) out.push({ key: "status", label: ["ONLINE", "OFFLINE", "UNKNOWN"].filter((s) => f.status.has(s as DroneState["status"])).map((s) => presenceLabel[s as DroneState["status"]]).join(", ") });
  if (f.hasAlert) out.push({ key: "hasAlert", label: "Has open alert" });
  if (f.lowBattery) out.push({ key: "lowBattery", label: "Low battery" });
  return out;
}

/**
 * The drone table: a toolbar (title, how many of the fleet are shown, the
 * active filters as removable badges, the ID filter and a Columns menu),
 * sortable headers, pageSize rows a page, and a footer with the legend and
 * the pager. A row opens the drone's page; the row last opened keeps a
 * muted background and a left accent.
 */
export function DroneTable({ drones, total, alertsByDrone, rules, filters, onFilter, idText, onIdText, pageSize = TABLE_PAGE_SIZE }: DroneTableProps) {
  const router = useRouter();
  const [sort, setSort] = useState<Sort>(defaultSort);
  const [hidden, setHidden] = useState<ReadonlySet<Column>>(new Set());
  const [selected, setSelected] = useState<string>();
  // The page is per filter set: a new filter starts from the first page.
  const filterKey = JSON.stringify([...filters.status].sort()) + filters.q + filters.hasAlert + filters.lowBattery;
  const [paging, setPaging] = useState({ key: filterKey, page: 0 });
  const pages = Math.max(1, Math.ceil(drones.length / pageSize));
  const page = Math.min(paging.key === filterKey ? paging.page : 0, pages - 1);
  const setPage = (p: number) => setPaging({ key: filterKey, page: p });
  const sorted = sortDrones(drones, sort);
  const rows = sorted.slice(page * pageSize, (page + 1) * pageSize);
  const temp = thresholdsFor(rules, "motor_temp_c");
  const now = useNow();
  const shown = columns.filter((c) => !hidden.has(c.id));

  const toggleSort = (key: SortKey) => setSort((s) => ({ key, dir: s.key === key ? (s.dir === "desc" ? "asc" : "desc") : key === "drone" ? "asc" : "desc" }));
  const open = (id: string) => {
    setSelected(id);
    router.push(`/drones/${encodeURIComponent(id)}`);
  };
  const badges = filterBadges(filters);

  return (
    <section aria-labelledby="drones-heading" className="min-w-0 overflow-hidden rounded-xl border bg-card text-card-foreground shadow-sm">
      <div className="flex flex-wrap items-center gap-2.5 px-4 py-3">
        <h2 id="drones-heading" className="text-[15px] font-semibold">
          Drones
        </h2>
        <span className="text-[13px] text-muted-foreground tabular-nums">{total === undefined ? `${n(drones.length)} shown` : `${n(drones.length)} of ${n(total)}`}</span>
        {badges.map((b) => (
          <Badge key={b.key} variant="secondary" className="gap-0.5 rounded-md pr-1">
            {b.label}
            <button
              type="button"
              aria-label={`Clear filter: ${b.label}`}
              onClick={() => onFilter({ [b.key]: b.key === "status" ? new Set() : false })}
              className="ml-0.5 inline-flex size-4 items-center justify-center rounded text-muted-foreground hover:text-foreground focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-none"
            >
              <X aria-hidden="true" className="size-3" />
            </button>
          </Badge>
        ))}
        <span className="flex-1" />
        <div className="relative w-full sm:w-52">
          <Search aria-hidden="true" className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
          <Input type="search" aria-label="Filter by drone ID" placeholder="Filter by ID" value={idText} onChange={(e) => onIdText(e.target.value)} className="h-8 pl-8 text-[13px] md:text-[13px]" />
        </div>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button variant="outline" size="sm">
              <Columns3 aria-hidden="true" />
              Columns
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            {columns.map((c) => (
              <DropdownMenuCheckboxItem
                key={c.id}
                checked={!hidden.has(c.id)}
                onCheckedChange={(on) =>
                  setHidden((h) => {
                    const next = new Set(h);
                    if (on) next.delete(c.id);
                    else next.add(c.id);
                    return next;
                  })
                }
              >
                {c.label}
              </DropdownMenuCheckboxItem>
            ))}
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
      <table aria-label="Drones" aria-rowcount={drones.length + 1} className="w-full text-sm">
        <TableHeader className="sticky top-14 z-[1] bg-card">
          <TableRow className="hover:bg-transparent">
            <SortHeader label="Drone" col="drone" sort={sort} onSort={toggleSort} className="w-[22%]" />
            {shown.map((c) => (
              <SortHeader key={c.id} label={c.label} col={c.sort} sort={sort} onSort={toggleSort} align={c.align} className={c.id === "status" ? "w-[20%]" : c.id === "alert" ? "w-[20%]" : "w-[17%]"} />
            ))}
            <TableHead className="w-8">
              <span className="sr-only">Open</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.length === 0 ? (
            <TableRow>
              <TableCell colSpan={shown.length + 2} className="p-6 text-center text-muted-foreground">
                No drones match.
              </TableCell>
            </TableRow>
          ) : (
            rows.map((d, i) => (
              <DroneRow
                key={d.drone_id}
                drone={d}
                index={page * pageSize + i + 2}
                selected={selected === d.drone_id}
                alerts={alertsByDrone?.get(d.drone_id)}
                feedLoaded={alertsByDrone !== undefined}
                temp={temp}
                shown={shown}
                now={now}
                onOpen={open}
              />
            ))
          )}
        </TableBody>
      </table>
      <div className="flex flex-wrap items-center gap-2 border-t px-4 py-2.5 text-[13px] text-muted-foreground">
        <span className="flex-1">{temp.critical && `▲ = above hard limit (${temp.critical.value} °C)`}</span>
        <span className="tabular-nums">{drones.length === 0 ? "0 of 0" : `${n(page * pageSize + 1)}–${n(Math.min(drones.length, (page + 1) * pageSize))} of ${n(drones.length)}`}</span>
        <Button variant="outline" size="sm" disabled={page === 0} onClick={() => setPage(page - 1)}>
          Previous
        </Button>
        <Button variant="outline" size="sm" disabled={page >= pages - 1} onClick={() => setPage(page + 1)}>
          Next
        </Button>
      </div>
    </section>
  );
}

/** A column header that sorts the table, saying which way it is sorted. */
function SortHeader({ label, col, sort, onSort, align, className }: { label: string; col: SortKey; sort: Sort; onSort: (key: SortKey) => void; align?: "right"; className?: string }) {
  const active = sort.key === col;
  const Icon = !active ? ArrowUpDown : sort.dir === "asc" ? ArrowUp : ArrowDown;
  return (
    <TableHead aria-sort={active ? (sort.dir === "asc" ? "ascending" : "descending") : "none"} className={cn("px-2 text-xs font-medium text-muted-foreground", align === "right" && "text-right", className)}>
      <button
        type="button"
        onClick={() => onSort(col)}
        className={cn("inline-flex h-8 items-center gap-1 rounded px-2 hover:text-foreground focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-none", active && "text-foreground", align === "right" && "flex-row-reverse")}
      >
        {label}
        <Icon aria-hidden="true" className={cn("size-3.5", !active && "opacity-50")} />
      </button>
    </TableHead>
  );
}

/** One drone's row; memoised, so a change to one drone re-renders only its row. */
const DroneRow = memo(function DroneRow({
  drone: d,
  index,
  selected,
  alerts,
  feedLoaded,
  temp,
  shown,
  now,
  onOpen,
}: {
  drone: DroneState;
  index: number;
  selected: boolean;
  alerts: readonly Alert[] | undefined;
  feedLoaded: boolean;
  temp: ReturnType<typeof thresholdsFor>;
  shown: typeof columns;
  now: number;
  onOpen: (id: string) => void;
}) {
  const offline = d.status !== "ONLINE";
  const worst = alerts?.[0];
  const has = (c: Column) => shown.some((s) => s.id === c);
  return (
    <TableRow aria-rowindex={index} data-state={selected ? "selected" : undefined} onClick={() => onOpen(d.drone_id)} className="h-[46px] cursor-pointer">
      <th scope="row" className={cn("px-4 text-left font-mono text-[13px] font-medium", selected && "shadow-[inset_3px_0_0_var(--foreground)]")}>
        <Link
          href={`/drones/${encodeURIComponent(d.drone_id)}`}
          onClick={(e) => e.stopPropagation()}
          className="rounded underline-offset-4 hover:underline focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-none"
        >
          {d.drone_id}
        </Link>
      </th>
      {has("status") && (
        <TableCell className="px-4">
          <span className="flex items-center gap-1.5">
            <StatusDot status={d.status} />
            {presenceLabel[d.status]}
            <span className={cn("text-muted-foreground", offline && d.last_seen_at && "text-status-warning")}>· {agoShort(d.last_seen_at, now)}</span>
          </span>
        </TableCell>
      )}
      {has("battery") && (
        <TableCell className="px-4 tabular-nums">
          {offline ? (
            d.battery_pct === undefined ? (
              <span className="text-muted-foreground">—</span>
            ) : (
              <span className="text-muted-foreground">
                {Math.round(d.battery_pct)} <span className="text-xs">(last)</span>
              </span>
            )
          ) : (
            <BatteryBar pct={d.battery_pct} />
          )}
        </TableCell>
      )}
      {has("temp") && (
        <TableCell className="px-4 text-right">
          <ThresholdValue value={offline ? undefined : d.motor_temp_c} thresholds={temp} />
        </TableCell>
      )}
      {has("alert") && (
        <TableCell className="px-4">
          {d.open_alerts === 0 ? (
            <span className="text-muted-foreground">—</span>
          ) : worst ? (
            <AlertTypeBadge rule={worst.rule} severity={worst.severity} more={d.open_alerts - 1} />
          ) : (
            <AlertTypeBadge severity={d.worst_severity ?? "WARN"} more={feedLoaded ? d.open_alerts - 1 : 0} />
          )}
        </TableCell>
      )}
      <TableCell className="px-2 text-muted-foreground">
        <ChevronRight aria-hidden="true" className="size-4" />
      </TableCell>
    </TableRow>
  );
});

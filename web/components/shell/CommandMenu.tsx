"use client";

import { Search } from "lucide-react";
import { useRouter } from "next/navigation";
import { type KeyboardEvent, useEffect, useId, useMemo, useState } from "react";

import { AlertTypeBadge } from "@/components/common/AlertTypeBadge";
import { StatusDot } from "@/components/common/StatusDot";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { Kbd } from "@/components/ui/kbd";
import type { Alert, DroneState } from "@/lib/api";
import { isDroneId } from "@/lib/droneId";
import { compareDrones } from "@/lib/fleetFilters";
import { agoShort } from "@/lib/time";
import { compareAlerts, useAlerts } from "@/lib/useAlerts";
import { useFleet } from "@/lib/useFleet";
import { useNow } from "@/lib/useNow";
import { cn } from "@/lib/utils";

/** How many drones the menu lists for a query. */
export const MENU_DRONES = 8;

/** One row of the menu: where it goes, and what it shows. */
export type MenuItem = { id: string; href: string; group: "Drones" | "Actions"; drone?: DroneState; label?: string };

/**
 * The menu's items for query: the drones whose ID contains it (the list's
 * own order, MENU_DRONES at most); "Open <query>" when the query is a drone
 * ID and no listed drone matches it (a drone the list has not loaded, or
 * one that never reported, which gets the not-found page); and, with a
 * query, the actions that take it to the dashboard's log and table filters.
 */
export function menuItems(query: string, drones: readonly DroneState[] | undefined): MenuItem[] {
  const q = query.trim();
  const needle = q.toLowerCase();
  const matches = (drones ?? [])
    .filter((d) => d.drone_id.toLowerCase().includes(needle))
    .sort(compareDrones)
    .slice(0, MENU_DRONES);
  const items: MenuItem[] = matches.map((d) => ({ id: `drone:${d.drone_id}`, href: `/drones/${encodeURIComponent(d.drone_id)}`, group: "Drones", drone: d }));
  if (q !== "" && isDroneId(q) && matches.length === 0) items.push({ id: `open:${q}`, href: `/drones/${encodeURIComponent(q)}`, group: "Drones", label: `Open “${q}”` });
  if (q !== "") {
    items.push({ id: "logs", href: `/?device=${encodeURIComponent(q)}`, group: "Actions", label: `Show logs for “${q}”` });
    items.push({ id: "table", href: `/?q=${encodeURIComponent(q)}`, group: "Actions", label: `Filter table to IDs containing “${q}”` });
  }
  return items;
}

/**
 * The drone search: a trigger in the top bar (a search box on desktops, an
 * icon button on phones) and ⌘K or Ctrl+K open a dialog that lists drones
 * as the query is typed, with their presence and alert, and two actions
 * that filter the dashboard. Enter opens the chosen item, ⌘Enter in a new
 * tab, Escape closes. The fleet is read only while the dialog is open.
 */
export function CommandMenu() {
  const [open, setOpen] = useState(false);
  useEffect(() => {
    const onKey = (e: globalThis.KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setOpen((o) => !o);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);
  return (
    <>
      <Button variant="outline" aria-keyshortcuts="Meta+K Control+K" onClick={() => setOpen(true)} className="hidden h-9 w-[300px] justify-start gap-2 px-2.5 font-normal text-muted-foreground md:inline-flex">
        <Search aria-hidden="true" className="size-[15px]" />
        <span className="flex-1 text-left">Search drones…</span>
        <Kbd className="text-foreground/70">⌘K</Kbd>
      </Button>
      <Button variant="ghost" size="icon" aria-label="Search drones" onClick={() => setOpen(true)} className="size-11 md:hidden">
        <Search aria-hidden="true" className="size-[18px]" />
      </Button>
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent showCloseButton={false} className="top-0 left-0 h-full max-w-none translate-x-0 translate-y-0 gap-0 overflow-hidden rounded-none p-0 sm:top-[12%] sm:left-1/2 sm:h-auto sm:max-w-[560px] sm:-translate-x-1/2 sm:rounded-xl">
          <DialogTitle className="sr-only">Search drones</DialogTitle>
          <DialogDescription className="sr-only">Type a drone ID. Enter opens the chosen drone; the actions filter the dashboard.</DialogDescription>
          {open && <MenuBody onClose={() => setOpen(false)} />}
        </DialogContent>
      </Dialog>
    </>
  );
}

/** The dialog's inside: the query, the results and the key hints; it reads the fleet while mounted. */
function MenuBody({ onClose }: { onClose: () => void }) {
  const router = useRouter();
  const { drones } = useFleet();
  const feed = useAlerts();
  const now = useNow();
  const [query, setQuery] = useState("");
  const [active, setActive] = useState(0);
  const list = useMemo(() => (drones ? [...drones.values()] : undefined), [drones]);
  const items = useMemo(() => menuItems(query, list), [query, list]);
  const current = Math.min(active, Math.max(0, items.length - 1));
  const worstOf = useMemo(() => {
    const by = new Map<string, Alert>();
    for (const a of [...(feed.alerts ?? [])].sort(compareAlerts)) if (a.status !== "RESOLVED" && !by.has(a.drone_id)) by.set(a.drone_id, a);
    return by;
  }, [feed.alerts]);
  const listId = useId();
  const go = (item: MenuItem, newTab: boolean) => {
    if (newTab) window.open(item.href, "_blank", "noopener");
    else router.push(item.href);
    onClose();
  };
  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === "ArrowDown") {
      e.preventDefault();
      setActive(items.length === 0 ? 0 : (current + 1) % items.length);
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      setActive(items.length === 0 ? 0 : (current - 1 + items.length) % items.length);
    } else if (e.key === "Enter" && items[current]) {
      e.preventDefault();
      go(items[current], e.metaKey || e.ctrlKey);
    }
  };
  const groups = (["Drones", "Actions"] as const).map((g) => ({ name: g, items: items.filter((i) => i.group === g) }));
  return (
    <>
      <div className="flex h-[52px] items-center gap-2.5 border-b px-4">
        <Search aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
        <input
          role="combobox"
          aria-label="Search drones"
          aria-expanded="true"
          aria-controls={listId}
          aria-activedescendant={items[current] ? `${listId}-${items[current].id}` : undefined}
          aria-autocomplete="list"
          autoComplete="off"
          spellCheck={false}
          placeholder="Drone ID, e.g. drn-0042"
          value={query}
          onChange={(e) => {
            setQuery(e.target.value);
            setActive(0);
          }}
          onKeyDown={onKeyDown}
          className="h-full min-w-0 flex-1 bg-transparent font-mono text-[15px] outline-none placeholder:font-sans placeholder:text-muted-foreground"
        />
        <Kbd className="text-foreground/70">esc</Kbd>
      </div>
      <div id={listId} role="listbox" aria-label="Results" className="max-h-[60vh] overflow-y-auto p-1.5">
        {!list && <p className="px-2.5 py-2 text-sm text-muted-foreground">Loading drones…</p>}
        {list && !items.some((i) => i.group === "Drones") && <p className="px-2.5 py-2 text-sm text-muted-foreground">No drones match</p>}
        {groups
          .filter((g) => g.items.length > 0)
          .map((g, gi) => (
            <div key={g.name} role="group" aria-labelledby={`${listId}-${g.name}`}>
              {gi > 0 && <div aria-hidden="true" className="mx-1 my-1.5 h-px bg-border" />}
              <div id={`${listId}-${g.name}`} className="px-2.5 pt-2 pb-1 text-xs font-medium text-muted-foreground">
                {g.name}
              </div>
              {g.items.map((item) => {
                const index = items.indexOf(item);
                const selected = index === current;
                return (
                  <div
                    key={item.id}
                    id={`${listId}-${item.id}`}
                    role="option"
                    aria-selected={selected}
                    onMouseEnter={() => setActive(index)}
                    onClick={(e) => go(item, e.metaKey || e.ctrlKey)}
                    className={cn("flex h-11 cursor-pointer items-center gap-2.5 rounded-lg px-2.5 text-sm md:h-10", selected && "bg-muted")}
                  >
                    {item.drone ? (
                      <>
                        <StatusDot status={item.drone.status} />
                        <span className="font-mono text-[13px] font-medium">{item.drone.drone_id}</span>
                        <DroneHint drone={item.drone} worst={worstOf.get(item.drone.drone_id)} now={now} />
                      </>
                    ) : (
                      <>
                        {item.group === "Actions" && (
                          <span aria-hidden="true" className="w-4 text-center text-muted-foreground">
                            ⌕
                          </span>
                        )}
                        <span>{item.label}</span>
                      </>
                    )}
                    <span className="flex-1" />
                    {selected && <span className="text-xs text-muted-foreground">{item.group === "Drones" ? "Open details ↵" : "Go ↵"}</span>}
                  </div>
                );
              })}
            </div>
          ))}
      </div>
      <div className="flex gap-4 border-t px-4 py-2.5 text-xs text-muted-foreground [&_kbd]:text-foreground/70">
        <span>
          <Kbd>↑↓</Kbd> navigate
        </span>
        <span>
          <Kbd>↵</Kbd> open
        </span>
        <span className="hidden sm:inline">
          <Kbd>⌘↵</Kbd> open in new tab
        </span>
        <span className="sm:hidden">
          <Kbd>esc</Kbd> close
        </span>
      </div>
    </>
  );
}

/** What a listed drone shows beside its name: its alert type, or a short status. */
function DroneHint({ drone: d, worst, now }: { drone: DroneState; worst: Alert | undefined; now: number }) {
  if (d.open_alerts > 0) return worst ? <AlertTypeBadge rule={worst.rule} severity={worst.severity} more={d.open_alerts - 1} /> : <AlertTypeBadge severity={d.worst_severity ?? "WARN"} />;
  if (d.status !== "ONLINE") return <span className="text-xs text-status-warning">{d.status === "OFFLINE" ? "Offline" : "Unknown"} · {agoShort(d.last_seen_at, now)}</span>;
  const parts = [d.battery_pct !== undefined && `${Math.round(d.battery_pct)}%`, d.motor_temp_c !== undefined && `${d.motor_temp_c.toFixed(1)} °C`].filter(Boolean);
  return parts.length > 0 ? <span className="text-xs text-muted-foreground tabular-nums">{parts.join(" · ")}</span> : null;
}

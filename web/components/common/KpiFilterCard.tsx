"use client";

import type { ReactNode } from "react";

import { Skeleton } from "@/components/ui/skeleton";
import { cn } from "@/lib/utils";

const tones = { nominal: "text-status-nominal", warning: "text-status-warning", critical: "text-status-critical" };

/**
 * A fleet count as a card that is also a filter: pressing it filters the
 * drone table, and the pressed card gets a ring and a "Filtering" tag.
 * Until the count loads the value pulses; if it could not be loaded, it
 * shows a dash (the dashboard says why above the cards).
 */
export function KpiFilterCard({
  label,
  value,
  tone,
  aside,
  footer,
  pressed,
  onClick,
  loading = false,
}: {
  label: string;
  /** The count, formatted; undefined while loading or failed. */
  value: ReactNode | undefined;
  /** The value's colour when it is not zero. */
  tone?: keyof typeof tones;
  /** Beside the value: "/ 1,010", "34 critical · 2 warning". */
  aside?: ReactNode;
  /** Under the value: a progress bar, or a line such as "12 unacknowledged > 5 min". */
  footer?: ReactNode;
  pressed: boolean;
  onClick: () => void;
  loading?: boolean;
}) {
  return (
    <button
      type="button"
      aria-pressed={pressed}
      onClick={onClick}
      data-slot="card"
      className={cn(
        "flex cursor-pointer flex-col gap-1.5 rounded-xl border bg-card p-3 text-left text-card-foreground shadow-sm transition-colors hover:bg-accent/40 focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-none sm:gap-2 sm:px-4 sm:py-3.5",
        pressed && "border-foreground ring-1 ring-foreground",
      )}
    >
      <span className="flex items-center justify-between gap-2 text-xs text-muted-foreground sm:text-[13px]">
        {label}
        {pressed && <span className="rounded bg-foreground px-1.5 py-px text-[11px] font-medium text-background">Filtering</span>}
      </span>
      <span className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5">
        {value === undefined ? (
          loading ? (
            <span aria-busy="true" className="inline-flex h-8 items-center">
              <span className="sr-only">Loading</span>
              <Skeleton className="h-6 w-14" />
            </span>
          ) : (
            <span className="text-2xl font-semibold text-muted-foreground sm:text-[26px]">—</span>
          )
        ) : (
          <span className={cn("text-2xl font-semibold tabular-nums sm:text-[26px]", tone && tones[tone])}>{value}</span>
        )}
        {aside && <span className="text-xs text-muted-foreground sm:text-[13px]">{aside}</span>}
      </span>
      {footer}
    </button>
  );
}

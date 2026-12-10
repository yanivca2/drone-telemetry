"use client";

import { Pause, Play, Search } from "lucide-react";
import { useId } from "react";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { type MinLevel, type SourceFilter, minLevels, sources } from "@/lib/logFilters";

export type LogToolbarProps = {
  level: MinLevel;
  source: SourceFilter;
  /** The device search box's text. */
  device: string;
  /** Drone IDs the device search suggests. */
  droneIds: readonly string[];
  /** The view is locked to one drone: no device search. */
  deviceLocked?: boolean;
  paused: boolean;
  /** Lines received while paused. */
  newLines: number;
  onLevel: (level: MinLevel) => void;
  onSource: (source: SourceFilter) => void;
  onDevice: (text: string) => void;
  onPause: () => void;
  onResume: () => void;
};

/** The live log view's controls: pause, severity, source and device search. */
export function LogToolbar(p: LogToolbarProps) {
  const options = useId();
  return (
    <div className="flex flex-wrap items-center gap-2">
      {p.paused ? (
        <Button size="sm" variant="secondary" onClick={p.onResume}>
          <Play aria-hidden="true" />
          Resume
        </Button>
      ) : (
        <Button size="sm" variant="outline" onClick={p.onPause}>
          <Pause aria-hidden="true" />
          Pause
        </Button>
      )}
      {/* Not a live region: it changes every frame while lines arrive. */}
      <span className="text-sm text-muted-foreground tabular-nums">
        {p.paused && `${p.newLines.toLocaleString("en-US")} new ${p.newLines === 1 ? "line" : "lines"}`}
      </span>
      <div role="group" aria-label="Minimum severity" className="ml-auto flex gap-1">
        {minLevels.map(({ level, label }) => (
          <Button key={level} size="sm" variant={p.level === level ? "secondary" : "outline"} aria-pressed={p.level === level} onClick={() => p.onLevel(level)}>
            {label}
          </Button>
        ))}
      </div>
      <div role="group" aria-label="Source" className="flex gap-1">
        {sources.map(({ source, label }) => (
          <Button key={source} size="sm" variant={p.source === source ? "secondary" : "outline"} aria-pressed={p.source === source} onClick={() => p.onSource(source)}>
            {label}
          </Button>
        ))}
      </div>
      {!p.deviceLocked && (
        <div className="relative w-full sm:w-48">
          <Search aria-hidden="true" className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
          <Input type="search" aria-label="Filter logs by device" placeholder="Device" list={options} value={p.device} onChange={(e) => p.onDevice(e.target.value)} className="h-8 pl-8" />
          <datalist id={options}>
            {p.droneIds.map((id) => (
              <option key={id} value={id} />
            ))}
          </datalist>
        </div>
      )}
    </div>
  );
}

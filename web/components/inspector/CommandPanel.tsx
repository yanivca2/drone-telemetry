"use client";

import { TriangleAlert } from "lucide-react";
import { memo, useId, useState } from "react";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import type { Command, CommandRequest, DroneState } from "@/lib/api";
import { clockUTC } from "@/lib/time";
import { type LocalCommand, useCommands } from "@/lib/useCommands";
import { useNow } from "@/lib/useNow";
import { cn } from "@/lib/utils";

/** Set Reporting Interval's range in seconds: the server's 200–60,000 ms. */
const MIN_INTERVAL_S = 0.2;
const MAX_INTERVAL_S = 60;

/** The interval field's value in whole milliseconds, or why it is not one. */
export function parseInterval(text: string): { ms: number } | { error: string } {
  const s = Number(text.trim());
  if (text.trim() === "" || !Number.isFinite(s) || s < MIN_INTERVAL_S || s > MAX_INTERVAL_S) {
    return { error: `Enter ${MIN_INTERVAL_S} to ${MAX_INTERVAL_S} seconds` };
  }
  return { ms: Math.round(s * 1000) };
}

/** A command as words: "Return to base", "Set reporting interval to 5 s". */
export function describe(request: CommandRequest): string {
  if (request.type === "RETURN_TO_BASE") return "Return to base";
  return `Set reporting interval to ${(request.params?.interval_ms ?? 0) / 1000} s`;
}

/**
 * The reporting interval the drone runs at, as far as the dashboard knows:
 * that of the newest completed Set reporting interval among commands
 * (newest first); undefined when none has completed. The API does not
 * report the interval itself.
 */
export function currentIntervalMs(commands: readonly Command[] | undefined): number | undefined {
  return commands?.find((c) => c.type === "SET_REPORTING_INTERVAL" && c.status === "COMPLETED")?.params.interval_ms;
}

/** What useCommands gives a drone's page, shared by the Commands card and the Return to base button. */
export type DroneCommands = ReturnType<typeof useCommands>;

/**
 * The drone page's Commands card: the Reporting interval field with Set
 * interval, and the History of the drone's last commands, each following
 * its state live. A click never waits on the drone (web dashboard design,
 * "Command panel and async UX"). Return to base sits in the page's header
 * (or its bottom bar on phones) and sends through the same commands.
 */
export function CommandPanel({ droneId, status, commands: c, compact = false }: { droneId: string; status?: DroneState["status"]; commands: DroneCommands; compact?: boolean }) {
  const { pending, commands, error, refetch, send, retry, sentAtOf } = c;
  const [interval, setInterval] = useState("5");
  const [touched, setTouched] = useState(false);
  const parsed = parseInterval(interval);
  const invalid = "error" in parsed;
  const fieldId = useId();
  const errorId = useId();
  const current = currentIntervalMs(commands);

  return (
    <section aria-labelledby="commands-heading" className="overflow-hidden rounded-xl border bg-card text-card-foreground shadow-sm">
      <h2 id="commands-heading" className="px-4 pt-3.5 pb-3 text-[15px] font-semibold">
        Commands
      </h2>
      {status === "OFFLINE" && (
        <p role="note" className="mx-4 mb-3 flex items-center gap-2 rounded-lg border border-status-warning/50 p-3 text-sm">
          <TriangleAlert aria-hidden="true" className="size-4 shrink-0 text-status-warning" />
          {droneId} is offline: commands will probably time out.
        </p>
      )}
      <form
        className="flex flex-col gap-1.5 px-4 pb-4"
        onSubmit={(e) => {
          e.preventDefault();
          setTouched(true);
          if ("ms" in parsed) send({ type: "SET_REPORTING_INTERVAL", params: { interval_ms: parsed.ms } });
        }}
      >
        <Label htmlFor={fieldId} className="text-[13px]">
          Reporting interval
        </Label>
        <div className="flex gap-2">
          <div className={cn("flex min-w-0 flex-1 items-center rounded-md border border-input pr-2.5 shadow-xs focus-within:border-ring focus-within:ring-[3px] focus-within:ring-ring/50", compact ? "h-11" : "h-9", touched && invalid && "border-destructive")}>
            <Input
              id={fieldId}
              type="number"
              inputMode="decimal"
              step="any"
              min={MIN_INTERVAL_S}
              max={MAX_INTERVAL_S}
              value={interval}
              onChange={(e) => {
                setInterval(e.target.value);
                setTouched(true);
              }}
              aria-invalid={touched && invalid}
              aria-describedby={touched && invalid ? errorId : undefined}
              className="h-full border-0 shadow-none focus-visible:ring-0"
            />
            <span className="text-[13px] text-muted-foreground">{compact ? "s" : "seconds"}</span>
          </div>
          <Button type="submit" variant="outline" disabled={invalid} className={compact ? "h-11" : undefined}>
            Set interval
          </Button>
        </div>
        {touched && invalid ? (
          <p id={errorId} className="text-xs text-status-critical">
            {parsed.error}
          </p>
        ) : (
          <p className="text-xs text-muted-foreground">How often the drone sends telemetry.{current !== undefined && ` Current: ${current / 1000} s.`}</p>
        )}
      </form>
      <div className="flex flex-col gap-2.5 border-t px-4 pt-3 pb-4">
        <h3 className="text-xs font-medium text-muted-foreground">History</h3>
        {(pending.length > 0 || (commands && commands.length > 0)) && (
          <ul aria-label="Commands" className="flex flex-col gap-2">
            {/* Clicks from here come first, whether or not the list has loaded. */}
            {pending.map((l) =>
              l.command ? (
                <CommandItem key={l.key} command={l.command} sentAt={l.at} />
              ) : (
                <LocalRow key={l.key} local={l} onRetry={retry} />
              ),
            )}
            {commands?.map((c) => <CommandItem key={c.command_id} command={c} sentAt={sentAtOf(c.command_id)} />)}
          </ul>
        )}
        {error && !commands ? (
          <div role="alert" className="flex flex-col items-start gap-2 rounded-lg border p-4 text-sm text-status-critical">
            Could not load the commands: {error.message}
            <Button size="sm" variant="outline" onClick={refetch}>
              Retry
            </Button>
          </div>
        ) : !commands ? (
          <div role="status" aria-busy="true" aria-label="Loading commands" className="flex flex-col gap-2">
            {[0, 1].map((i) => (
              <Skeleton key={i} className="h-12 rounded-lg border" />
            ))}
          </div>
        ) : (
          commands.length === 0 &&
          pending.length === 0 && (
            <div className="flex flex-col items-center gap-1 rounded-lg border border-dashed px-3 py-4 text-center">
              <span className="text-[13px] font-medium">No commands sent yet</span>
              <span className="text-xs text-muted-foreground">Return to base and interval changes show up here with their status.</span>
            </div>
          )
        )}
      </div>
    </section>
  );
}

/** A click not answered yet (Sending), or refused (Not sent, with Retry). */
function LocalRow({ local, onRetry }: { local: LocalCommand; onRetry: (l: LocalCommand) => void }) {
  const label = describe(local.request);
  return (
    <li aria-label={label} data-state={local.state} className="flex items-center justify-between gap-2 rounded-lg border p-3 text-sm">
      <span className="font-medium">{label}</span>
      {local.state === "sending" ? (
        <span className="text-muted-foreground">Sending…</span>
      ) : (
        <span className="flex items-center gap-2 text-status-critical">
          Not sent: {local.error}
          {local.retryable && (
            <Button size="sm" variant="outline" onClick={() => onRetry(local)} aria-label={`Retry ${label}`}>
              Retry
            </Button>
          )}
        </span>
      )}
    </li>
  );
}

const seconds = (from: string, to: string) => Math.max(0, (Date.parse(to) - Date.parse(from)) / 1000);
const fmtSeconds = (s: number) => `${s < 10 ? s.toFixed(1) : Math.round(s)} s`;

const statusView: Record<Command["status"], { label: string; className: string }> = {
  PENDING: { label: "Pending", className: "text-muted-foreground" },
  DELIVERED: { label: "Delivered", className: "text-status-info" },
  COMPLETED: { label: "Completed", className: "text-status-nominal" },
  FAILED: { label: "Failed", className: "text-status-critical" },
  TIMED_OUT: { label: "Timed out", className: "text-status-warning" },
};

/** One command and where it stands; memoised, so one command's change re-renders only its row. */
const CommandItem = memo(function CommandItem({ command: c, sentAt }: { command: Command; sentAt?: number }) {
  const label = describe(c);
  const view = statusView[c.status];
  return (
    <li aria-label={label} data-status={c.status} className="flex items-center justify-between gap-2 rounded-lg border p-3 text-sm">
      <span className="font-medium">{label}</span>
      <span className={cn("text-right", view.className)}>
        {view.label}
        <span className="ml-2 tabular-nums text-muted-foreground">
          <StatusDetail command={c} sentAt={sentAt} />
        </span>
      </span>
    </li>
  );
});

/**
 * What the row says beside its state: a live timer while Pending, then times
 * and reasons. The timer counts from the click, when this tab sent it, so
 * the browser's clock is not compared with the server's.
 */
function StatusDetail({ command: c, sentAt }: { command: Command; sentAt?: number }) {
  switch (c.status) {
    case "PENDING":
      return <Waiting since={sentAt ?? Date.parse(c.created_at)} />;
    case "DELIVERED":
      return <>received {c.delivered_at ? clockUTC(c.delivered_at) : ""}</>;
    case "COMPLETED":
      return <>in {fmtSeconds(seconds(c.created_at, c.finished_at ?? c.created_at))}</>;
    case "FAILED":
      return <>{c.detail ?? "no reason given"}</>;
    case "TIMED_OUT": {
      const late = c.late_result;
      return (
        <>
          No final answer from the drone within {Math.round(seconds(c.created_at, c.expires_at))} s
          {late && (
            <>
              ; drone reported {late.state}
              {Date.parse(late.received_at) >= Date.parse(c.expires_at) ? ` ${fmtSeconds(seconds(c.expires_at, late.received_at))}` : ""} after the
              deadline
              {late.detail ? ` (${late.detail})` : ""}
            </>
          )}
        </>
      );
    }
  }
}

/** "waiting 4 s" since a client time, kept current by its own clock. */
function Waiting({ since }: { since: number }) {
  const now = useNow();
  return <>waiting {Math.max(0, Math.floor((now - since) / 1000))} s</>;
}

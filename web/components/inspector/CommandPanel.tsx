"use client";

import { TriangleAlert } from "lucide-react";
import { memo, useId, useState } from "react";

import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Input } from "@/components/ui/input";
import type { Command, CommandRequest, DroneState } from "@/lib/api";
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

/** A command as words: "Return to Base", "Set reporting interval to 5 s". */
export function describe(request: CommandRequest): string {
  if (request.type === "RETURN_TO_BASE") return "Return to Base";
  return `Set reporting interval to ${(request.params?.interval_ms ?? 0) / 1000} s`;
}

/**
 * The Drone Inspector's command panel: Return to Base and Set Reporting
 * Interval, and the drone's last commands, each following its state live.
 * A click never waits on the drone (web dashboard design, "Command panel and
 * async UX").
 */
export function CommandPanel({ droneId, status }: { droneId: string; status?: DroneState["status"] }) {
  const { pending, commands, error, refetch, send, retry, sentAtOf } = useCommands(droneId);
  const [interval, setInterval] = useState("5");
  const [touched, setTouched] = useState(false);
  const parsed = parseInterval(interval);
  const invalid = "error" in parsed;
  const fieldId = useId();
  const errorId = useId();

  return (
    <section aria-labelledby="commands-heading" className="flex flex-col gap-3">
      <h2 id="commands-heading" className="text-lg font-semibold">
        Commands
      </h2>
      {status === "OFFLINE" && (
        <p role="note" className="flex items-center gap-2 rounded-lg border border-status-warning/50 p-3 text-sm">
          <TriangleAlert aria-hidden="true" className="size-4 shrink-0 text-status-warning" />
          {droneId} is offline: commands will probably time out.
        </p>
      )}
      <div className="flex flex-wrap items-end gap-3">
        <Button onClick={() => send({ type: "RETURN_TO_BASE" })}>Return to Base</Button>
        <form
          className="flex flex-wrap items-end gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            setTouched(true);
            if ("ms" in parsed) send({ type: "SET_REPORTING_INTERVAL", params: { interval_ms: parsed.ms } });
          }}
        >
          <label htmlFor={fieldId} className="flex flex-col gap-1 text-sm">
            Reporting interval (s)
            <Input
              id={fieldId}
              inputMode="decimal"
              className="w-28"
              value={interval}
              onChange={(e) => {
                setInterval(e.target.value);
                setTouched(true);
              }}
              aria-invalid={touched && invalid}
              aria-describedby={touched && invalid ? errorId : undefined}
            />
          </label>
          <Button type="submit" variant="outline" disabled={invalid}>
            Set interval
          </Button>
          {touched && invalid && (
            <p id={errorId} className="w-full text-sm text-status-critical">
              {parsed.error}
            </p>
          )}
        </form>
      </div>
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
        pending.length === 0 && <p className="rounded-lg border p-6 text-center text-sm text-muted-foreground">No commands sent yet</p>
      )}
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
/** A time as HH:MM:SS in UTC, as the chart and the log rows show times. */
const clock = (t: string) => new Date(t).toLocaleTimeString("en-GB", { hour12: false, timeZone: "UTC" });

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
      return <>received {c.delivered_at ? clock(c.delivered_at) : ""}</>;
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

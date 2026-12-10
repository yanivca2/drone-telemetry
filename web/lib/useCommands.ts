"use client";

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { toast } from "sonner";

import { ApiError, type Command, type CommandRequest, api } from "./api";
import { useLiveStream } from "./liveSocket";
import { type CommandEvent, isCommand } from "./messages";

/** How many of a drone's commands the panel lists. */
export const COMMAND_LIMIT = 20;

/** A command as words: "Return to base", "Set reporting interval to 5 s". */
export function describeCommand(request: CommandRequest): string {
  if (request.type === "RETURN_TO_BASE") return "Return to base";
  return `Set reporting interval to ${(request.params?.interval_ms ?? 0) / 1000} s`;
}

/** A double click within this many milliseconds sends nothing new. */
const DOUBLE_CLICK_MS = 500;

/** The query key of a drone's commands. */
const commandKeys = { drone: (droneId: string) => ["commands", droneId] as const };

export type Commands = ReadonlyMap<string, Command>;

/**
 * How far along a command is. A command only moves forward (Pending, then
 * Delivered, then one final state), so of two copies the one further along
 * is the newer: the commands stream carries no version.
 */
const progress: Record<Command["status"], number> = { PENDING: 0, DELIVERED: 1, COMPLETED: 2, FAILED: 2, TIMED_OUT: 2 };

/** When a late result came, as a number (times are compared parsed: their text forms vary). */
const lateAt = (c: Command) => (c.late_result ? Date.parse(c.late_result.received_at) : -Infinity);

/**
 * Whether incoming should replace have: further along, or as far with a
 * late result kept since (the server keeps the latest: a result replaces a
 * receipt, a failure a completion).
 */
const replaces = (incoming: Command, have: Command | undefined) =>
  !have || progress[incoming.status] > progress[have.status] || (incoming.status === have.status && lateAt(incoming) > lateAt(have));

/** Newest first: by creation, then by ID (time-ordered). */
const newestFirst = (a: Command, b: Command) => b.created_at.localeCompare(a.created_at) || b.command_id.localeCompare(a.command_id);

/**
 * Adds commands to cmds, each kept at its furthest state, and keeps the
 * newest COMMAND_LIMIT. Returns cmds itself when nothing changed.
 */
export function mergeCommands(cmds: Commands | undefined, incoming: Command[]): Map<string, Command> {
  let next: Map<string, Command> | undefined;
  for (const c of incoming) {
    if (!replaces(c, (next ?? cmds)?.get(c.command_id))) continue;
    next ??= new Map(cmds);
    next.set(c.command_id, c);
  }
  if (next && next.size > COMMAND_LIMIT) {
    next = new Map([...next.values()].sort(newestFirst).slice(0, COMMAND_LIMIT).map((c) => [c.command_id, c]));
  }
  return next ?? (cmds as Map<string, Command> | undefined) ?? new Map();
}

/**
 * A command the operator sent from here: not answered yet (sending),
 * refused (not-sent), or taken (sent) while the drone's list has not loaded.
 */
export type LocalCommand = {
  key: string; // its Idempotency-Key, reused on retry
  request: CommandRequest;
  state: "sending" | "not-sent" | "sent";
  at: number; // client time of the click
  error?: string; // why it was not sent
  retryable?: boolean; // whether sending it again can help
  command?: Command; // once sent
};

const sameRequest = (a: CommandRequest, b: CommandRequest) =>
  a.type === b.type && a.params?.interval_ms === b.params?.interval_ms;

/**
 * A drone's commands, live: the newest COMMAND_LIMIT from REST, kept up to
 * date by the commands stream (each copy kept at its furthest state), and
 * the commands sent from here, shown as soon as they are clicked, whether
 * or not the list has loaded (web dashboard design, "Command panel and
 * async UX"). A click never waits on the drone: its row shows Sending, then
 * follows the server, with a toast once the server has taken it; a failed
 * send shows Not sent, with a toast, and its retry reuses the
 * Idempotency-Key.
 */
export function useCommands(droneId: string) {
  const qc = useQueryClient();
  const key = commandKeys.drone(droneId);
  const buffer = useRef<CommandEvent[]>([]);

  const list = useQuery({
    queryKey: key,
    queryFn: async ({ signal }) => {
      // Checked like stream events: a command the dashboard cannot show is left out.
      const snapshot = (await api.droneCommands(droneId, COMMAND_LIMIT, signal)).filter(isCommand);
      const merged = mergeCommands(mergeCommands(qc.getQueryData<Commands>(key), snapshot), buffer.current);
      buffer.current = [];
      return merged;
    },
  });

  useLiveStream(
    "commands",
    { drone_id: droneId },
    {
      onEvent: (raw) => {
        const e = raw as CommandEvent;
        if (qc.getQueryData(key) === undefined) {
          buffer.current.push(e); // no list yet
          return;
        }
        qc.setQueryData<Commands>(key, (old) => mergeCommands(old, [e]));
      },
      onResync: () => void qc.invalidateQueries({ queryKey: key }),
    },
  );

  const [locals, setLocals] = useState<LocalCommand[]>([]);
  const lastClick = useRef<{ request: CommandRequest; at: number } | undefined>(undefined);
  // When this tab sent each command (client time), for its Pending timer.
  const sentAt = useRef(new Map<string, number>());
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => void (mounted.current = false);
  }, []);

  const update = (key: string, change: (l: LocalCommand) => LocalCommand | undefined) => {
    if (!mounted.current) return;
    setLocals((ls) => ls.flatMap((l) => (l.key === key ? (change(l) ?? []) : [l])));
  };

  const post = useCallback(
    async (local: LocalCommand) => {
      try {
        const command = await api.sendCommand(droneId, local.request, local.key);
        toast("Command sent", { description: `${describeCommand(local.request)} · ${droneId}` });
        sentAt.current.set(command.command_id, local.at);
        const key = commandKeys.drone(droneId);
        if (qc.getQueryData(key) === undefined) {
          // No list yet: the row shows the command until the list holds it.
          buffer.current.push({ ...command, kind: "command" });
          update(local.key, (l) => ({ ...l, state: "sent", command }));
          return;
        }
        qc.setQueryData<Commands>(key, (old) => mergeCommands(old, [command]));
        update(local.key, () => undefined);
      } catch (err) {
        const error = (err as Error).message; // fetch and the client throw only Errors
        toast.error("Command not sent", { description: `${describeCommand(local.request)} · ${droneId}: ${error}` });
        // A refusal of the request itself (400, 404) stays one on retry.
        const retryable = !(err instanceof ApiError) || err.status >= 500;
        update(local.key, (l) => ({ ...l, state: "not-sent", error, retryable }));
      }
    },
    [droneId, qc],
  );

  /** Sends a command; a second click on the same command within DOUBLE_CLICK_MS sends nothing new. */
  const send = useCallback(
    (request: CommandRequest) => {
      const now = Date.now();
      const last = lastClick.current;
      if (last && sameRequest(last.request, request) && now - last.at < DOUBLE_CLICK_MS) return;
      lastClick.current = { request, at: now };
      const local: LocalCommand = { key: crypto.randomUUID(), request, state: "sending", at: now };
      setLocals((ls) => [local, ...ls]);
      void post(local);
    },
    [post],
  );

  /** Sends a command that was not sent again, with its first Idempotency-Key. */
  const retry = useCallback(
    (local: LocalCommand) => {
      const again: LocalCommand = { ...local, state: "sending", error: undefined, retryable: undefined };
      setLocals((ls) => ls.map((l) => (l.key === local.key ? again : l)));
      void post(again);
    },
    [post],
  );

  const commands = useMemo(() => (list.data ? [...list.data.values()].sort(newestFirst) : undefined), [list.data]);
  // A click whose command the list holds (the stream may bring it before
  // the POST's answer) is that command's row already.
  const pending = useMemo(() => {
    const held = new Set(commands?.map((c) => c.idempotency_key));
    return locals.filter((l) => !held.has(l.key));
  }, [commands, locals]);

  const refetch = useCallback(() => void qc.invalidateQueries({ queryKey: commandKeys.drone(droneId) }), [qc, droneId]);
  const sentAtOf = useCallback((id: string) => sentAt.current.get(id), []);
  return { pending, commands, error: list.error, refetch, send, retry, sentAtOf };
}

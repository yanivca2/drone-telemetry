/**
 * LiveSocket: the dashboard's one WebSocket to the server's /ws (web
 * dashboard design, "Data and state management"; protocol in the central
 * server design). Views subscribe to streams through it; it shares one
 * server subscription between views that want the same stream and filter,
 * reconnects with backoff, subscribes again after a reconnect, and tells
 * views whenever they may have missed something: a resync from the server,
 * a gap in seq, or a reconnect. Every message is checked first (messages.ts);
 * a malformed one is dropped, counted and reported on the console.
 */

import { WS_BACKOFF_MAX_MS, WS_BACKOFF_MIN_MS, WS_IDLE_TIMEOUT_MS } from "./config";
import { isEventData, parseMessage } from "./messages";

/** The socket's state, as the LiveBadge shows it. */
export type SocketState = "connecting" | "live" | "reconnecting";

export type StreamName = "fleet" | "alerts" | "commands" | "logs" | "telemetry";

/** A subscription's filter; see the server's protocol. */
export type StreamFilter = {
  drone_id?: string;
  severity?: string[];
  source?: string;
};

/**
 * Why a view may have missed events: the server said so (resync), a message
 * never arrived (gap in seq), or the connection was lost (reconnect).
 */
export type ResyncReason = "resync" | "gap" | "reconnect";

/** Why the server refused a subscription (its error message). */
export type StreamError = { code: string; message: string };

/** What a view does with its subscription's messages. */
export type StreamHandlers = {
  /** An event's data. */
  onEvent: (data: unknown) => void;
  /** count events of the stream were dropped here (logs, telemetry). */
  onSkipped?: (count: number) => void;
  /** Events may have been missed, for reason: reload the snapshot. */
  onResync?: (reason: ResyncReason) => void;
  /** The server refused the subscription; it is not tried again. */
  onError?: (error: StreamError) => void;
};

/**
 * The wait before reconnect attempt n (0-based): doubling from min up to
 * max, then jittered down by up to half (random in [0, 1)), so tabs that lost
 * the server together do not all come back at the same instant.
 */
export function backoffDelay(attempt: number, min: number, max: number, random: () => number = Math.random): number {
  return Math.min(max, min * 2 ** attempt) * (0.5 + random() / 2);
}

type Subscription = {
  id: string;
  stream: StreamName;
  filter: StreamFilter;
  handlers: Set<StreamHandlers>;
  /** Set once the server refused it: never sent again. */
  refused?: StreamError;
};

/** Streams whose views hold state that a lost event leaves wrong until reloaded. */
const STATE_STREAMS: ReadonlySet<StreamName> = new Set(["fleet", "alerts", "commands"]);

/** How often, at most, the console hears about dropped invalid messages. */
const INVALID_WARN_INTERVAL_MS = 10_000;

/** A key that is the same for equal (stream, filter) pairs. */
function keyOf(stream: StreamName, filter: StreamFilter): string {
  const severity = filter.severity ? [...filter.severity].sort() : undefined;
  return JSON.stringify([stream, filter.drone_id ?? null, severity ?? null, filter.source ?? null]);
}

export type LiveSocketOptions = {
  /** The first wait before reconnecting; default WS_BACKOFF_MIN_MS. */
  minBackoffMs?: number;
  /** The longest wait; default WS_BACKOFF_MAX_MS. */
  maxBackoffMs?: number;
  /** Source of the jitter; default Math.random. */
  random?: () => number;
  /** Silence after which the connection counts as dead; default WS_IDLE_TIMEOUT_MS. */
  idleTimeoutMs?: number;
};

export class LiveSocket {
  private ws: WebSocket | null = null;
  private retry: ReturnType<typeof setTimeout> | undefined;
  private idle: ReturnType<typeof setTimeout> | undefined;
  private running = false;
  private attempt = 0;
  private opened = false; // a connection has been open before: the next open is a reconnect
  private lastSeq = 0;
  private invalid = 0;
  private lastWarnAt = Number.NEGATIVE_INFINITY;
  private nextId = 0;
  private stateValue: SocketState = "connecting";
  private lastMessage: number | undefined;
  private readonly stateListeners = new Set<() => void>();
  private readonly byKey = new Map<string, Subscription>();
  private readonly byId = new Map<string, Subscription>();

  constructor(
    private readonly url: string,
    private readonly options: LiveSocketOptions = {},
  ) {}

  /** Messages dropped as malformed since the socket was made. */
  get invalidMessages(): number {
    return this.invalid;
  }

  /** The current state. */
  get state(): SocketState {
    return this.stateValue;
  }

  /**
   * Client time (ms) of the last message from the server, heartbeats
   * included; undefined before the first. The live badge reads it to tell
   * fresh data from stale.
   */
  get lastMessageAt(): number | undefined {
    return this.lastMessage;
  }

  /** How many stream subscriptions the views hold: with none, no data is expected, so none can be stale. */
  get subscriptions(): number {
    return this.byId.size;
  }

  /** Calls listener whenever the state changes; returns a function that stops it. */
  onState = (listener: () => void): (() => void) => {
    this.stateListeners.add(listener);
    return () => this.stateListeners.delete(listener);
  };

  /** Connects, and keeps connecting until stop. Calling it again does nothing. */
  start(): void {
    if (this.running) return;
    this.running = true;
    this.attempt = 0;
    this.opened = false;
    this.setState("connecting");
    this.connect();
  }

  /** Disconnects and stops reconnecting. Subscriptions are kept for the next start. */
  stop(): void {
    this.running = false;
    clearTimeout(this.retry);
    clearTimeout(this.idle);
    const ws = this.ws;
    this.ws = null;
    ws?.close();
    this.setState("connecting");
  }

  /**
   * Subscribes handlers to stream with filter. Views asking for the same
   * stream and filter share one server subscription. Returns a function
   * that ends this view's interest; the server subscription ends with the
   * last one.
   */
  subscribe(stream: StreamName, filter: StreamFilter, handlers: StreamHandlers): () => void {
    const key = keyOf(stream, filter);
    let sub = this.byKey.get(key);
    if (!sub) {
      sub = { id: `s${++this.nextId}`, stream, filter, handlers: new Set() };
      this.byKey.set(key, sub);
      this.byId.set(sub.id, sub);
      this.sendSubscribe(sub);
    }
    const added = { ...handlers }; // a distinct entry, even for the same object twice
    sub.handlers.add(added);
    const s = sub;
    if (s.refused) {
      const refused = s.refused;
      // Refused already: tell this view too, unless it has left meanwhile.
      queueMicrotask(() => {
        if (s.handlers.has(added)) added.onError?.(refused);
      });
    }
    return () => {
      if (!s.handlers.delete(added) || s.handlers.size > 0) return;
      this.byKey.delete(key);
      this.byId.delete(s.id);
      if (!s.refused) this.send({ type: "unsubscribe", sub: s.id });
    };
  }

  private connect(): void {
    const ws = new WebSocket(this.url);
    this.ws = ws;
    // Only the current socket can open or receive: stop clears this.ws
    // before closing, and a socket closed before opening sends nothing.
    ws.addEventListener("open", () => {
      const reconnect = this.opened;
      this.opened = true;
      this.attempt = 0;
      this.lastSeq = 0; // seq counts per connection, from 1
      for (const sub of this.byId.values()) this.sendSubscribe(sub);
      this.setState("live");
      this.armIdle(ws);
      // Whatever happened while disconnected was missed.
      if (reconnect) this.resyncAll("reconnect");
    });
    ws.addEventListener("message", (e: MessageEvent) => {
      if (this.ws !== ws) return; // given up on: its late messages count for nothing
      this.lastMessage = Date.now();
      this.armIdle(ws);
      this.receive(e.data);
    });
    ws.addEventListener("close", () => this.dropped(ws));
  }

  /**
   * Gives up on ws, if it is still the current socket, and schedules a
   * reconnect. Its close event, or a later call, then does nothing.
   */
  private dropped(ws: WebSocket): void {
    if (this.ws !== ws) return; // closed by stop, or given up on already
    clearTimeout(this.idle);
    this.ws = null;
    this.setState("reconnecting");
    const { minBackoffMs = WS_BACKOFF_MIN_MS, maxBackoffMs = WS_BACKOFF_MAX_MS, random } = this.options;
    const delay = backoffDelay(this.attempt++, minBackoffMs, maxBackoffMs, random);
    this.retry = setTimeout(() => this.connect(), delay);
  }

  /**
   * (Re)starts the silence timer: the server sends something at least every
   * heartbeat, so a connection silent for the idle timeout is dead even if
   * the browser has not noticed. It reconnects at once rather than wait for
   * the dead connection's closing handshake to time out.
   */
  private armIdle(ws: WebSocket): void {
    clearTimeout(this.idle);
    this.idle = setTimeout(() => {
      this.dropped(ws);
      ws.close();
    }, this.options.idleTimeoutMs ?? WS_IDLE_TIMEOUT_MS);
  }

  private receive(raw: unknown): void {
    let v: unknown;
    try {
      v = JSON.parse(String(raw));
    } catch {
      return this.dropInvalid(() => "not JSON");
    }
    // seq first: even a message dropped below used up its number.
    const seq = typeof v === "object" && v !== null ? (v as { seq?: unknown }).seq : undefined;
    if (Number.isSafeInteger(seq)) {
      // A gap is a loss the server did not report.
      if (seq !== this.lastSeq + 1) this.resyncAll("gap");
      this.lastSeq = seq as number;
    }
    const m = parseMessage(v);
    if (!m) return this.dropInvalid(() => `a message ${JSON.stringify(String(raw).slice(0, 80))}`);
    if (m.type === "heartbeat") return;
    const sub = this.byId.get(m.sub);
    if (!sub) return; // ended meanwhile, or not ours
    if (m.type === "error") {
      const error = { code: m.code, message: m.message };
      sub.refused = error;
      for (const h of [...sub.handlers]) h.onError?.(error);
      return;
    }
    if (m.type === "event" && !isEventData(sub.stream, m.data)) {
      this.dropInvalid(() => `a ${sub.stream} event`);
      // A state stream's view now lacks a change it can only get back from
      // its snapshot; a lost line or frame needs nothing more.
      if (STATE_STREAMS.has(sub.stream)) for (const h of [...sub.handlers]) h.onResync?.("gap");
      return;
    }
    for (const h of [...sub.handlers]) {
      if (m.type === "event") h.onEvent(m.data);
      else if (m.type === "skipped") h.onSkipped?.(m.count);
      else h.onResync?.("resync");
    }
  }

  /** Drops a malformed message: counted, and reported at most every 10 s (what describes it, only then). */
  private dropInvalid(what: () => string): void {
    this.invalid++;
    const now = Date.now();
    if (now - this.lastWarnAt < INVALID_WARN_INTERVAL_MS) return;
    this.lastWarnAt = now;
    console.warn(`LiveSocket: dropped ${what()} that does not follow the protocol (${this.invalid} dropped so far)`);
  }

  private resyncAll(reason: ResyncReason): void {
    for (const sub of [...this.byId.values()]) for (const h of [...sub.handlers]) h.onResync?.(reason);
  }

  private sendSubscribe(sub: Subscription): void {
    if (sub.refused) return; // no retry
    const filter = Object.keys(sub.filter).length > 0 ? sub.filter : undefined;
    this.send({ type: "subscribe", sub: sub.id, stream: sub.stream, filter });
  }

  private send(message: object): void {
    if (this.ws?.readyState === WebSocket.OPEN) this.ws.send(JSON.stringify(message));
  }

  private setState(state: SocketState): void {
    if (state === this.stateValue) return;
    this.stateValue = state;
    for (const l of [...this.stateListeners]) l();
  }
}

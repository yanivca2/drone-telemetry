import { LOG_BUFFER_LINES } from "./config";
import type { LogEntry, LogLine } from "./live";
import { LogBuffer } from "./logBuffer";

/** A "N lines skipped" divider in the log view. */
export type SkippedMarker = { id: number; skipped: number };

/** What the log view lists: log lines and skipped dividers, oldest first. */
export type LogItem = LogEntry | SkippedMarker;

export function isSkipped(item: LogItem): item is SkippedMarker {
  return "skipped" in item;
}

/** A stored line's identity, as the database keys it (drone, boot, seq, timestamp). */
const lineKey = (l: LogLine) => `${l.drone_id}\u0000${l.boot_id}\u0000${l.seq}\u0000${l.timestamp}`;

/**
 * The live log view's lines, held outside React. Live lines and dividers go
 * into lines, a fixed ring. While paused they collect in a second ring of the
 * same size instead, and newWhilePaused counts every one exactly; resume
 * appends them. While a backfill is loading, live items wait in a third ring
 * and follow the backfilled lines, without the lines both delivered. Items
 * get their IDs as they enter lines, so IDs grow from oldest to newest there
 * (the view relies on it). Every change bumps version, which the view polls
 * once per animation frame.
 */
export class LogFeed {
  readonly lines: LogBuffer<LogItem>;
  private held: LogBuffer<LogItem>;
  private pending: LogBuffer<LogItem>;
  private nextId = 0;
  private heldLines = 0;
  private changes = 0;
  private gen = 0;
  private state: { paused: boolean; loading: boolean; failed: boolean } = { paused: false, loading: false, failed: false };

  constructor(readonly capacity: number = LOG_BUFFER_LINES) {
    this.lines = new LogBuffer(capacity);
    this.held = new LogBuffer(capacity);
    this.pending = new LogBuffer(capacity);
  }

  get version(): number {
    return this.changes;
  }

  /** Increases on every reset: a new view of the stream. */
  get generation(): number {
    return this.gen;
  }

  get paused(): boolean {
    return this.state.paused;
  }

  /** A backfill is in flight; live items wait for it. */
  get loading(): boolean {
    return this.state.loading;
  }

  /** The last backfill failed; the view shows live lines only. */
  get backfillFailed(): boolean {
    return this.state.failed;
  }

  /** Log lines received while paused, all of them, even past the ring's size. */
  get newWhilePaused(): number {
    return this.heldLines;
  }

  /** A live log line from the stream. */
  line(line: LogLine): void {
    // A retried batch can deliver the same line again, so key on a local ID.
    this.route({ ...line, id: -1 });
  }

  /**
   * The server dropped count lines of this subscription. Markers with no
   * line between them make one divider: the server may report one gap in
   * several markers (their counts add up).
   */
  skipped(count: number): void {
    this.route({ id: -1, skipped: count });
  }

  /**
   * Starts a new view (after a filter change, a resync or a return to the
   * tab): empties every ring, resumes, and waits for backfilled. Returns
   * the generation that backfilled must name.
   */
  reset(): number {
    this.lines.clear();
    this.held.clear();
    this.pending.clear();
    this.heldLines = 0;
    this.state = { paused: false, loading: true, failed: false };
    this.changes++;
    return ++this.gen;
  }

  /**
   * The stored lines for generation gen, newest first as the API returns
   * them. They go in oldest first, then the live items that arrived
   * meanwhile, leaving out lines the backfill already had. A later
   * generation's call, or a call when not loading, is ignored.
   */
  backfilled(gen: number, stored: readonly LogLine[]): void {
    if (gen !== this.gen || !this.state.loading) return;
    const seen = new Set<string>();
    for (let i = stored.length - 1; i >= 0; i--) {
      seen.add(lineKey(stored[i]));
      this.show({ ...stored[i], id: -1 });
    }
    this.finishLoading(seen, false);
  }

  /** The backfill for generation gen failed: show the live items that waited. */
  backfillError(gen: number): void {
    if (gen !== this.gen || !this.state.loading) return;
    this.finishLoading(new Set(), true);
  }

  /** Freezes the view: new items collect aside. */
  pause(): void {
    if (this.state.paused) return;
    this.state = { ...this.state, paused: true };
    this.changes++;
  }

  /**
   * Appends what collected while paused and unfreezes. If the second ring
   * had to drop lines, it was full: one divider takes the place of its
   * oldest item and counts that too, so the divider fits in the view.
   */
  resume(): void {
    if (!this.state.paused) return;
    let kept = this.held.toArray();
    let lost = this.heldLines - kept.filter((i) => !isSkipped(i)).length;
    if (lost > 0) {
      const oldest = kept[0];
      kept = kept.slice(1);
      lost += isSkipped(oldest) ? oldest.skipped : 1;
      this.show({ id: -1, skipped: lost });
    }
    for (const item of kept) this.show(item);
    this.held.clear();
    this.heldLines = 0;
    this.state = { ...this.state, paused: false };
    this.changes++;
  }

  private finishLoading(seen: Set<string>, failed: boolean): void {
    this.state = { ...this.state, loading: false, failed };
    for (const item of this.pending.toArray()) {
      if (isSkipped(item) || !seen.has(lineKey(item))) this.deliver(item);
    }
    this.pending.clear();
    this.changes++;
  }

  private route(item: LogItem): void {
    if (this.state.loading) add(this.pending, item);
    else this.deliver(item);
    this.changes++;
  }

  /** Into the view, or aside while paused. */
  private deliver(item: LogItem): void {
    if (!this.state.paused) return this.show(item);
    add(this.held, item);
    if (!isSkipped(item)) this.heldLines++;
  }

  /** Into the view, with the next ID. */
  private show(item: LogItem): void {
    add(this.lines, { ...item, id: this.nextId++ });
  }
}

/**
 * Pushes item onto ring, or, if item is a divider and the newest item there
 * is one too, adds its count to that one (which keeps its ID).
 */
function add(ring: LogBuffer<LogItem>, item: LogItem): void {
  const last = ring.newest();
  if (isSkipped(item) && last && isSkipped(last)) ring.replaceNewest({ ...last, skipped: last.skipped + item.skipped });
  else ring.push(item);
}

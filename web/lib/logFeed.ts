import { LOG_BUFFER_LINES, LOG_RATE_SKIPPING_S, LOG_RATE_WINDOW_S } from "./config";
import type { LogEntry, LogLine } from "./live";
import { LogBuffer } from "./logBuffer";

/** The stream's rate while it skips continuously: lines a second in all, and those it sends. */
export type LiveRate = { total: number; shown: number };

/** A "N lines skipped" divider in the log view. */
export type SkippedMarker = { id: number; skipped: number };

/** A divider with a notice, such as lines possibly missing after a reconnect. */
export type NoticeMarker = { id: number; notice: string };

/** What the log view lists: log lines and dividers, oldest first. */
export type LogItem = LogEntry | SkippedMarker | NoticeMarker;

export function isSkipped(item: LogItem): item is SkippedMarker {
  return "skipped" in item;
}

export function isNotice(item: LogItem): item is NoticeMarker {
  return "notice" in item;
}

/** Whether item is a log line, not a divider. */
export function isLine(item: LogItem): item is LogEntry {
  return !isSkipped(item) && !isNotice(item);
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
 *
 * Bursts of skipping show as dividers. When skipping is continuous (skipped
 * markers in at least skippingS of the last windowS whole seconds, checked
 * by tick once a second), rate says so instead and skipped markers make no
 * divider, until skipping stops being continuous.
 */
export class LogFeed {
  readonly lines: LogBuffer<LogItem>;
  private held: LogBuffer<LogItem>;
  private pending: LogBuffer<LogItem>;
  private nextId = 0;
  private heldLines = 0;
  private changes = 0;
  private gen = 0;
  private lead: string | undefined;
  private state: { paused: boolean; loading: boolean; failed: boolean } = { paused: false, loading: false, failed: false };
  /** Per whole second (epoch seconds): stream lines, lines skipped, and whether a skipped marker came. */
  private seconds = new Map<number, { lines: number; skipped: number; marked: boolean }>();
  private live: LiveRate | undefined;

  constructor(
    readonly capacity: number = LOG_BUFFER_LINES,
    private readonly now: () => number = Date.now,
    private readonly windowS: number = LOG_RATE_WINDOW_S,
    private readonly skippingS: number = LOG_RATE_SKIPPING_S,
  ) {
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

  /** The stream's rate while skipping is continuous; undefined otherwise. */
  get rate(): LiveRate | undefined {
    return this.live;
  }

  /** Log lines received while paused, all of them, even past the ring's size. */
  get newWhilePaused(): number {
    return this.heldLines;
  }

  /** A live log line from the stream. */
  line(line: LogLine): void {
    // A retried batch can deliver the same line again, so key on a local ID.
    this.second().lines++;
    this.route({ ...line, id: -1 });
  }

  /**
   * The server dropped count lines of this subscription. Markers with no
   * line between them make one divider: the server may report one gap in
   * several markers (their counts add up).
   */
  skipped(count: number): void {
    const s = this.second();
    s.skipped += count;
    s.marked = true;
    if (!this.live) this.route({ id: -1, skipped: count });
  }

  /**
   * Once a second: whether skipping is continuous over the last windowS
   * whole seconds, and the rate over them if so.
   */
  tick(): void {
    const current = Math.floor(this.now() / 1000);
    let lines = 0;
    let skipped = 0;
    let marked = 0;
    for (const [at, s] of this.seconds) {
      if (at < current - this.windowS) this.seconds.delete(at);
      else if (at < current) {
        lines += s.lines;
        skipped += s.skipped;
        if (s.marked) marked++;
      }
    }
    const next = marked >= this.skippingS ? { total: Math.round((lines + skipped) / this.windowS), shown: Math.round(lines / this.windowS) } : undefined;
    if (next?.total === this.live?.total && next?.shown === this.live?.shown) return;
    this.live = next;
    this.changes++;
  }

  /** This second's tally. */
  private second() {
    const at = Math.floor(this.now() / 1000);
    let s = this.seconds.get(at);
    if (!s) this.seconds.set(at, (s = { lines: 0, skipped: 0, marked: false }));
    return s;
  }

  /**
   * A divider with text, where the stream may have lost lines it did not
   * count (a gap in seq). The same notice twice in a row shows once.
   */
  notice(text: string): void {
    this.route({ id: -1, notice: text });
  }

  /**
   * Starts a new view (after a filter change, a reconnect or a return to the
   * tab): empties every ring, resumes, and waits for backfilled. lead, if
   * given, is a notice shown first, before the backfilled lines. Returns the
   * generation that backfilled must name.
   */
  reset(lead?: string): number {
    this.lead = lead;
    this.lines.clear();
    this.held.clear();
    this.pending.clear();
    this.heldLines = 0;
    this.seconds.clear();
    this.live = undefined;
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
    this.showLead();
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
    this.showLead();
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
    let lost = this.heldLines - kept.filter(isLine).length;
    if (lost > 0) {
      const oldest = kept[0];
      kept = kept.slice(1);
      lost += isSkipped(oldest) ? oldest.skipped : isLine(oldest) ? 1 : 0;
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
      if (!isLine(item) || !seen.has(lineKey(item))) this.deliver(item);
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
    if (isLine(item)) this.heldLines++;
  }

  private showLead(): void {
    if (this.lead !== undefined) this.show({ id: -1, notice: this.lead });
    this.lead = undefined;
  }

  /** Into the view, with the next ID. */
  private show(item: LogItem): void {
    add(this.lines, { ...item, id: this.nextId++ });
  }
}

/**
 * Pushes item onto ring. A skipped divider right after another adds its
 * count to that one (which keeps its ID); a notice right after the same
 * notice is left out.
 */
function add(ring: LogBuffer<LogItem>, item: LogItem): void {
  const last = ring.newest();
  if (isSkipped(item) && last && isSkipped(last)) ring.replaceNewest({ ...last, skipped: last.skipped + item.skipped });
  else if (!(isNotice(item) && last && isNotice(last) && last.notice === item.notice)) ring.push(item);
}

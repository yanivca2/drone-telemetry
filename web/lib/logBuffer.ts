import { LOG_BUFFER_LINES } from "./config";

/**
 * A fixed-size ring of items, held outside React. When it is full, a push
 * overwrites the oldest item, so its memory never grows. Every change bumps
 * version, which a view polls once per animation frame.
 */
export class LogBuffer<T> {
  private readonly items: (T | undefined)[];
  /** Index of the oldest item. */
  private head = 0;
  private count = 0;
  private changes = 0;
  private overwritten = 0;

  constructor(readonly capacity: number = LOG_BUFFER_LINES) {
    if (!Number.isInteger(capacity) || capacity <= 0) throw new RangeError(`capacity must be a positive integer, got ${capacity}`);
    this.items = new Array<T | undefined>(capacity);
  }

  /** How many items the ring holds, at most capacity. */
  get size(): number {
    return this.count;
  }

  /**
   * How many items pushes have overwritten since the ring was made: a view
   * scrolled up moves back by the growth of this count to stay on its lines.
   * clear does not count.
   */
  get evicted(): number {
    return this.overwritten;
  }

  /** Changes on every push or clear; equal versions mean equal contents. */
  get version(): number {
    return this.changes;
  }

  /** Appends item as the newest, overwriting the oldest when full. */
  push(item: T): void {
    const tail = (this.head + this.count) % this.capacity;
    this.items[tail] = item;
    if (this.count < this.capacity) this.count++;
    else {
      this.head = (this.head + 1) % this.capacity;
      this.overwritten++;
    }
    this.changes++;
  }

  /** The item at index, 0 being the oldest; undefined outside 0..size-1. */
  at(index: number): T | undefined {
    if (!Number.isInteger(index) || index < 0 || index >= this.count) return undefined;
    return this.items[(this.head + index) % this.capacity];
  }

  /** The newest item; undefined when empty. */
  newest(): T | undefined {
    return this.at(this.count - 1);
  }

  /** Replaces the newest item (a no-op when empty). */
  replaceNewest(item: T): void {
    if (this.count === 0) return;
    this.items[(this.head + this.count - 1) % this.capacity] = item;
    this.changes++;
  }

  /** Every item, oldest first. */
  toArray(): T[] {
    return Array.from({ length: this.count }, (_, i) => this.items[(this.head + i) % this.capacity] as T);
  }

  /** Empties the ring, releasing its items. */
  clear(): void {
    this.items.fill(undefined);
    this.head = 0;
    this.count = 0;
    this.changes++;
  }
}

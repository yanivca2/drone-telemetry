/**
 * Versions are RFC 3339 UTC timestamps with up to nanosecond precision (the
 * server's view updated_at). Date.parse would round them to milliseconds, so
 * two versions a nanosecond apart would compare equal; compare them as text
 * instead, with the fraction padded to nine digits.
 */
export function versionKey(version: string): string {
  const m = /^(.*?)(?:\.(\d{1,9}))?Z$/.exec(version);
  if (!m) return version;
  return `${m[1]}.${(m[2] ?? "").padEnd(9, "0")}Z`;
}

/** Whether version a is newer than b. */
export function isNewer(a: string, b: string): boolean {
  return versionKey(a) > versionKey(b);
}

/** Something with an ID and a version, such as a drone's state. */
export type Versioned = { version: string };

/**
 * Merges incoming entities into current by key, keeping for each the one with
 * the newer version, so an older snapshot or event never overwrites a newer
 * one. Returns current itself when nothing changed.
 */
export function mergeNewer<T extends Versioned>(
  current: ReadonlyMap<string, T> | undefined,
  incoming: Iterable<T>,
  keyOf: (item: T) => string,
): Map<string, T> {
  let next: Map<string, T> | undefined;
  for (const item of incoming) {
    const key = keyOf(item);
    const have = (next ?? current)?.get(key);
    if (have && !isNewer(item.version, have.version)) continue;
    next ??= new Map(current);
    next.set(key, item);
  }
  return next ?? (current as Map<string, T> | undefined) ?? new Map();
}

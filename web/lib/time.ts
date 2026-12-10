/** How long ago an RFC 3339 time was, as of now: "just now", "12 s ago", "4 min ago", "3 h ago", "2 d ago". */
export function ago(time: string | undefined, now: number): string {
  if (!time) return "never";
  const s = Math.max(0, Math.floor((now - Date.parse(time)) / 1000));
  if (s < 2) return "just now";
  if (s < 60) return `${s} s ago`;
  if (s < 3600) return `${Math.floor(s / 60)} min ago`;
  if (s < 86400) return `${Math.floor(s / 3600)} h ago`;
  return `${Math.floor(s / 86400)} d ago`;
}

/**
 * The same, short, for a status cell or badge: "now", "12 s", "4 min",
 * "3 h", "2 d"; "never" without a time.
 */
export function agoShort(time: string | undefined, now: number): string {
  if (!time) return "never";
  const s = Math.max(0, Math.floor((now - Date.parse(time)) / 1000));
  if (s < 1) return "now";
  if (s < 60) return `${s} s`;
  if (s < 3600) return `${Math.floor(s / 60)} min`;
  if (s < 86400) return `${Math.floor(s / 3600)} h`;
  return `${Math.floor(s / 86400)} d`;
}

/** A time as HH:MM:SS in UTC, as the chart, the log rows and the command rows show times. */
export function clockUTC(time: string): string {
  return new Date(time).toLocaleTimeString("en-GB", { hour12: false, timeZone: "UTC" });
}

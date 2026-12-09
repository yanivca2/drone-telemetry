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

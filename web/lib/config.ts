/**
 * The central server's address for the browser (NEXT_PUBLIC_API_URL). Next.js
 * inlines it at build time, so changing it needs a rebuild. An empty value
 * falls back to the default.
 */
export const API_URL = apiUrlFrom(process.env.NEXT_PUBLIC_API_URL);

export function apiUrlFrom(value: string | undefined): string {
  return value?.trim() || "http://localhost:8080";
}

/** The live WebSocket URL for a server address: http becomes ws, https becomes wss. */
export function liveSocketUrl(apiUrl: string = API_URL): string {
  const url = new URL(apiUrl);
  url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
  url.pathname = `${url.pathname.replace(/\/+$/, "")}/ws`;
  url.search = "";
  url.hash = "";
  return url.toString();
}

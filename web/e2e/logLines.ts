import type { Page } from "@playwright/test";

/**
 * Records, in arrival order, the text of every log row the live log view
 * mounts that matches pattern. The view is a virtualised tail: with the full
 * fleet streaming, a given drone's line may be on screen for well under a
 * second, so check the record rather than what happens to be shown. Call it
 * before page.goto; the returned function reads the record so far.
 */
export async function recordLogLines(page: Page, pattern: RegExp): Promise<() => Promise<string[]>> {
  await page.addInitScript((source: string) => {
    const needle = new RegExp(source);
    const seen: string[] = [];
    (window as unknown as { recordedLogLines: string[] }).recordedLogLines = seen;
    new MutationObserver((records) => {
      for (const r of records) {
        for (const node of r.addedNodes) {
          if (node instanceof HTMLLIElement && node.closest('ol[aria-label="Log lines"]')) {
            const text = node.textContent ?? "";
            if (needle.test(text)) seen.push(text); // the list is oldest first
          }
        }
      }
    }).observe(document, { childList: true, subtree: true });
  }, pattern.source);
  return () => page.evaluate(() => (window as unknown as { recordedLogLines: string[] }).recordedLogLines.slice());
}

/**
 * Records, in arrival order, every log line of one drone from a logs
 * subscription the page opens on the server's socket, filtered to that
 * drone, as a row would read it: time, drone, source, level and message run
 * together. The fleet-wide stream is capped at WS_LOG_RATE lines a second,
 * so one drone's lines are rare in it; until the log view can filter by
 * drone (E7.4), drills that follow one drone read its own stream. Call it
 * after page.goto; the returned function reads the record so far.
 */
export async function recordDroneStream(page: Page, droneId: string, apiUrl = process.env.API_URL ?? "http://localhost:8080"): Promise<() => Promise<string[]>> {
  await page.evaluate(
    async ({ wsUrl, droneId }) => {
      const seen: string[] = [];
      (window as unknown as { droneStream: string[] }).droneStream = seen;
      const ws = new WebSocket(wsUrl);
      await new Promise((resolve, reject) => {
        ws.onopen = resolve;
        ws.onerror = reject;
      });
      ws.onmessage = (e) => {
        const m = JSON.parse(String(e.data));
        if (m.type !== "event" || m.sub !== "drill") return;
        const d = m.data;
        seen.push(`${String(d.timestamp).slice(11, 23)}${d.drone_id}${d.source}${d.level}${d.message}`);
      };
      ws.send(JSON.stringify({ type: "subscribe", sub: "drill", stream: "logs", filter: { drone_id: droneId } }));
    },
    { wsUrl: apiUrl.replace(/^http/, "ws") + "/ws", droneId },
  );
  return () => page.evaluate(() => (window as unknown as { droneStream: string[] }).droneStream.slice());
}

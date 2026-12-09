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

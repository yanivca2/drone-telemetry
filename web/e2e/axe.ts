import AxeBuilder from "@axe-core/playwright";
import type { Page } from "@playwright/test";

/**
 * A resolved alert fading out of the alert feed (NEXT_PUBLIC_ALERT_FADE_MS)
 * before it leaves. Its colours are mid-animation, so a scan that catches one
 * would measure a passing frame, not the page: the scans leave it out.
 */
export const FADING_ALERT = 'li[data-status="RESOLVED"][style*="alert-fade"]';

/** An accessibility scan of the page, without alerts fading out of the feed. */
export function axeScan(page: Page): AxeBuilder {
  return new AxeBuilder({ page }).exclude(FADING_ALERT);
}

/**
 * The scan's violations as one line each, "rule: impact, element", so a failing
 * check says what to fix rather than printing a bare array.
 */
export async function axeViolations(page: Page): Promise<string[]> {
  const { violations } = await axeScan(page).analyze();
  return violations.flatMap((v) => v.nodes.map((n) => `${v.id} (${v.impact}): ${n.target.join(" ")} ${n.failureSummary?.split("\n")[1]?.trim() ?? ""}`));
}

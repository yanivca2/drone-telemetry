import { describe, expect, test } from "vitest";

import {
  ALERT_AGE_WARN_MS, ALERT_FADE_MS, ALERT_GROUP_ROWS, CHART_GAP_MIN_MS, CHART_LIVE_FRAMES, CHART_RELOAD_MS, FLEET_RECONCILE_MS, HEALTH_POLL_MS, LIVE_STALE_MS, LOG_BACKFILL_LINES,
  LOG_BUFFER_LINES, LOG_SUMMARY_WINDOW_MS, TABLE_PAGE_SIZE, WS_BACKOFF_MAX_MS, WS_BACKOFF_MIN_MS, apiUrlFrom, intFrom, liveSocketUrl,
} from "./config";

describe("intFrom", () => {
  test("takes a positive whole number of milliseconds, else the default", () => {
    expect(intFrom("250", 500)).toBe(250);
    expect(intFrom(" 1000 ", 500)).toBe(1000);
    for (const bad of [undefined, "", "0", "-5", "1.5", "soon"]) expect(intFrom(bad, 500)).toBe(500);
  });

  test("the reconnect backoff defaults to 0.5 s and 10 s", () => {
    expect([WS_BACKOFF_MIN_MS, WS_BACKOFF_MAX_MS]).toEqual([500, 10_000]);
  });

  test("the log view keeps 5,000 lines and backfills 200 by default", () => {
    expect(LOG_BUFFER_LINES).toBe(5000);
    expect(LOG_BACKFILL_LINES).toBe(200);
  });

  test("the drone list reconciles with the summary after 5 s by default", () => {
    expect(FLEET_RECONCILE_MS).toBe(5000);
  });

  test("the health banner asks /readyz every 5 s by default", () => {
    expect(HEALTH_POLL_MS).toBe(5000);
  });

  test("a resolved alert fades out of the feed over 5 s by default", () => {
    expect(ALERT_FADE_MS).toBe(5000);
    expect([CHART_RELOAD_MS, CHART_GAP_MIN_MS, CHART_LIVE_FRAMES]).toEqual([60_000, 30_000, 4000]);
  });

  test("the redesign's limits: stale after 10 s, alerts amber after 5 min, 12 rows a page, 5 alerts a group, a 5-minute log summary", () => {
    expect([LIVE_STALE_MS, ALERT_AGE_WARN_MS, TABLE_PAGE_SIZE, ALERT_GROUP_ROWS, LOG_SUMMARY_WINDOW_MS]).toEqual([10_000, 300_000, 12, 5, 300_000]);
  });
});

describe("liveSocketUrl", () => {
  test.each([
    ["http://localhost:8080", "ws://localhost:8080/ws"],
    ["http://localhost:8080/", "ws://localhost:8080/ws"],
    ["https://fleet.example.com", "wss://fleet.example.com/ws"],
    ["https://fleet.example.com/api/?x=1#y", "wss://fleet.example.com/api/ws"],
  ])("%s -> %s", (api, ws) => {
    expect(liveSocketUrl(api)).toBe(ws);
  });

  test("defaults to the local server", () => {
    expect(liveSocketUrl()).toBe("ws://localhost:8080/ws");
  });
});

describe("apiUrlFrom", () => {
  test.each([
    [undefined, "http://localhost:8080"],
    ["", "http://localhost:8080"],
    ["  ", "http://localhost:8080"],
    ["https://fleet.example.com", "https://fleet.example.com"],
  ])("%j -> %s", (value, want) => {
    expect(apiUrlFrom(value)).toBe(want);
  });
});

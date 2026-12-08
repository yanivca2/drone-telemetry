import { describe, expect, test } from "vitest";

import { apiUrlFrom, liveSocketUrl } from "./config";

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

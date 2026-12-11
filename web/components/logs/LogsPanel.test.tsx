import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { Activity, type ReactNode, StrictMode } from "react";
import { beforeEach, describe, expect, test, vi } from "vitest";
import { axe } from "vitest-axe";

import { API_URL } from "@/lib/config";
import type { LogEntry, LogLine } from "@/lib/live";
import { LogBuffer } from "@/lib/logBuffer";
import type { LogItem } from "@/lib/logFeed";
import { LiveSocketProvider } from "@/lib/liveSocket";
import { type FakeLiveServer, installFakeLiveServer } from "@/test/fakeLiveServer";
import { server as msw } from "@/test/msw/server";
import { location, router } from "@/test/navigation";
import { installScrollBox } from "@/test/scrollBox";
import { setViewportWidth } from "@/test/viewport";

import { LOG_ROW_HEIGHT, LOG_ROW_HEIGHT_NARROW } from "./LogRow";

import { LiveBadge } from "../common/LiveBadge";
import { GAP_NOTICE, LogsPanel, RECONNECT_NOTICE, summarize } from "./LogsPanel";

const WS = "ws://localhost:8080/ws";

let lineSeq = 0;
function logLine(message: string, extra: Partial<LogLine> = {}): LogLine {
  lineSeq += 1;
  return {
    drone_id: "drn-0001", boot_id: "b1", seq: lineSeq, source: "kernel", level: "INFO",
    timestamp: "2026-12-08T12:00:01.250Z", error_code: 0, flow_id: lineSeq, message, ...extra,
  };
}

/** A fake server that numbers its messages per connection, as the real one does. */
class Live {
  private seq = 0;
  constructor(readonly server: FakeLiveServer) {}
  /** The ID of the logs subscription the view holds now. */
  get sub(): string {
    const msgs = this.server.received as { type: string; sub: string; stream?: string }[];
    const made = msgs.filter((m) => m.type === "subscribe" && m.stream === "logs").at(-1)?.sub;
    if (!made || msgs.some((m) => m.type === "unsubscribe" && m.sub === made)) throw new Error("no logs subscription");
    return made;
  }
  /** The filter of the last logs subscribe. */
  get filter(): unknown {
    const msgs = this.server.received as { type: string; stream?: string; filter?: unknown }[];
    return msgs.filter((m) => m.type === "subscribe" && m.stream === "logs").at(-1)?.filter;
  }
  line(line: LogLine) {
    this.server.send({ type: "event", sub: this.sub, stream: "logs", seq: ++this.seq, data: line });
  }
  skipped(count: number) {
    this.server.send({ type: "skipped", sub: this.sub, stream: "logs", count, seq: ++this.seq });
  }
  send(message: object) {
    this.server.send({ ...message, seq: ++this.seq });
  }
  /** Loses the next message: its seq number is never sent. */
  lose() {
    this.seq++;
  }
}

/** Stored lines the backfill returns (newest first), and the queries it was asked. */
function stored(lines: LogLine[] = []) {
  const asked: Record<string, string>[] = [];
  msw.use(
    http.get(`${API_URL}/api/logs`, ({ request }) => {
      asked.push(Object.fromEntries(new URL(request.url).searchParams));
      return HttpResponse.json({ lines, next_before: null });
    }),
  );
  return asked;
}

function view(node: ReactNode = <LogsPanel droneIds={["drn-0001", "drn-0002"]} />) {
  return (
    <LiveSocketProvider url={WS}>
      <LiveBadge />
      {node}
    </LiveSocketProvider>
  );
}

async function renderLive(node?: ReactNode) {
  const { server } = installFakeLiveServer(WS);
  const result = render(view(node));
  await waitFor(() => expect(screen.getByRole("status", { name: "Connection" })).toHaveTextContent(/^Live/));
  await waitFor(() => expect(server.received).toHaveLength(1));
  // The backfill starts after the first render; give it a frame to show, then wait for it to finish.
  await act(() => new Promise<void>((resolve) => setTimeout(resolve, 20)));
  await waitFor(() => expect(screen.queryByText("Loading earlier lines…")).not.toBeInTheDocument());
  return { live: new Live(server), ...result };
}

/** Follows a router.replace: the fake router does not change the URL itself. */
function followUrl(rerender: (ui: ReactNode) => void) {
  const to = router.replace.mock.calls.at(-1)?.[0] as string;
  location.searchParams = new URL(to, "http://x").searchParams;
  rerender(view());
}

const rows = () => within(screen.getByRole("list", { name: "Log lines" })).getAllByRole("listitem");
const messages = () => rows().map((r) => r.textContent);
/** The pill that counts lines received while paused, and resumes. */
const pill = () => screen.getByRole("button", { name: /new lines?$/ });
const levelGroup = () => screen.getByRole("radiogroup", { name: "Level" });
const level = (name: string) => within(levelGroup()).getByRole("radio", { name });

beforeEach(() => installScrollBox(600));

describe("LogsPanel", () => {
  test("shows the backfill oldest first, then live lines from the socket", async () => {
    location.searchParams = new URLSearchParams("severity=info");
    const asked = stored([logLine("stored 2"), logLine("stored 1")]);
    const { live } = await renderLive();
    expect(screen.getByRole("heading", { name: "Logs" })).toBeInTheDocument();
    expect(screen.getByText("Streaming")).toBeInTheDocument();
    expect(asked).toEqual([{ severity: "INFO,WARN,ERROR,CRITICAL", limit: "200" }]);
    expect(live.filter).toEqual({ severity: ["INFO", "WARN", "ERROR", "CRITICAL"] }); // Info+, both sources, no device

    live.line(logLine("boot ok"));
    live.line(logLine("dma timeout", { level: "ERROR", source: "agent" }));
    await waitFor(() => expect(rows()).toHaveLength(4));
    expect(messages()[0]).toContain("stored 1");
    expect(messages()[1]).toContain("stored 2");
    expect(messages()[3]).toBe("12:00:01.250drn-0001agentERRORdma timeout");
  });

  test("lines that arrive during the backfill follow it, without duplicates", async () => {
    const shared = logLine("in both");
    let release!: () => void;
    const gate = new Promise<void>((resolve) => (release = resolve));
    msw.use(
      http.get(`${API_URL}/api/logs`, async () => {
        await gate;
        return HttpResponse.json({ lines: [shared, logLine("older")], next_before: null });
      }),
    );
    const { server } = installFakeLiveServer(WS);
    render(view());
    await waitFor(() => expect(server.received).toHaveLength(1));
    const live = new Live(server);
    expect(await screen.findByText("Loading earlier lines…")).toBeInTheDocument();
    live.line(shared);
    live.line(logLine("after"));
    release();
    await waitFor(() => expect(rows()).toHaveLength(3));
    expect(messages().map((m) => m?.replace(/^.*INFO/, ""))).toEqual(["older", "in both", "after"]);
  });

  test("says when the backfill failed, and shows live lines", async () => {
    msw.use(http.get(`${API_URL}/api/logs`, () => HttpResponse.json({ type: "x", title: "down", status: 503 }, { status: 503 })));
    const { live } = await renderLive();
    expect(await screen.findByText("Could not load earlier lines; showing live lines only.")).toBeInTheDocument();
    live.line(logLine("live"));
    await waitFor(() => expect(rows()).toHaveLength(1));
  });

  test("shows the server's skipped markers as dividers, and a late tag on late lines", async () => {
    const { live } = await renderLive();
    live.line(logLine("on time"));
    live.skipped(1234);
    live.line(logLine("delayed", { late: true }));
    await waitFor(() => expect(rows()).toHaveLength(3));
    expect(screen.getByRole("separator", { name: "1,234 lines skipped" })).toBeInTheDocument();
    expect(within(rows()[2]).getByText("late")).toBeInTheDocument();
    expect(within(rows()[0]).queryByText("late")).not.toBeInTheDocument();
  });

  test("ignores messages it does not understand", async () => {
    const { live } = await renderLive();
    live.send({ type: "nonsense", sub: live.sub });
    live.line(logLine("still works"));
    await screen.findByText("still works");
    expect(rows()).toHaveLength(1);
  });

  test("shows a line delivered twice twice, without duplicate React keys", async () => {
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});
    const { live } = await renderLive();
    const line = logLine("retried");
    live.line(line);
    live.line(line);
    await waitFor(() => expect(screen.getAllByText("retried")).toHaveLength(2));
    expect(errors).not.toHaveBeenCalled();
    errors.mockRestore();
  });

  test("subscribes while mounted and ends it when unmounted", async () => {
    const { live, rerender } = await renderLive();
    const sub = live.sub;
    rerender(view(null));
    await waitFor(() => expect(live.server.received.at(-1)).toEqual({ type: "unsubscribe", sub }));
  });

  test("shows the server's refusal", async () => {
    const { live } = await renderLive();
    live.send({ type: "error", sub: live.sub, code: "unknown_severity", message: 'unknown severity "LOUD"' });
    expect(await screen.findByRole("alert")).toHaveTextContent('The server refused these logs: unknown severity "LOUD"');
  });

  describe("server-side filters", () => {
    test("severity is a minimum level, sent to the server, Warn by default fleet-wide; a change resubscribes, clears and backfills", async () => {
      const asked = stored();
      const user = userEvent.setup();
      const { live, rerender } = await renderLive();
      // Fleet-wide, the view starts at Warn+, with nothing in the URL.
      expect(level("Warn+")).toHaveAttribute("aria-checked", "true");
      expect(live.filter).toEqual({ severity: ["WARN", "ERROR", "CRITICAL"] });
      expect(asked).toEqual([{ severity: "WARN,ERROR,CRITICAL", limit: "200" }]);
      live.line(logLine("before", { level: "WARN" }));
      await screen.findByText("before");

      expect(within(levelGroup()).getAllByRole("radio").map((r) => r.textContent)).toEqual(["All", "Info+", "Warn+", "Error+", "Critical"]);
      await user.click(level("Info+"));
      expect(router.replace).toHaveBeenLastCalledWith("/?severity=info", { scroll: false });
      followUrl(rerender);
      expect(level("Info+")).toHaveAttribute("aria-checked", "true");
      expect(level("Warn+")).toHaveAttribute("aria-checked", "false");
      await waitFor(() => expect(live.filter).toEqual({ severity: ["INFO", "WARN", "ERROR", "CRITICAL"] }));
      await waitFor(() => expect(asked.at(-1)).toEqual({ severity: "INFO,WARN,ERROR,CRITICAL", limit: "200" }));
      await waitFor(() => expect(screen.queryByText("before")).not.toBeInTheDocument());

      await user.click(level("Error+"));
      expect(router.replace).toHaveBeenLastCalledWith("/?severity=err", { scroll: false });
      followUrl(rerender);
      await waitFor(() => expect(live.filter).toEqual({ severity: ["ERROR", "CRITICAL"] }));
      // Critical is the highest level, so it alone.
      await user.click(level("Critical"));
      expect(router.replace).toHaveBeenLastCalledWith("/?severity=critical", { scroll: false });
      followUrl(rerender);
      await waitFor(() => expect(live.filter).toEqual({ severity: ["CRITICAL"] }));
      await waitFor(() => expect(asked.at(-1)).toEqual({ severity: "CRITICAL", limit: "200" }));
      // All is everything: no severity goes to the server, and DEBUG lines show.
      await user.click(level("All"));
      expect(router.replace).toHaveBeenLastCalledWith("/?severity=all", { scroll: false });
      followUrl(rerender);
      await waitFor(() => expect(live.filter).toBeUndefined());
      await waitFor(() => expect(asked.at(-1)).toEqual({ limit: "200" }));
      live.line(logLine("trace", { level: "DEBUG" }));
      await screen.findByText("trace");
      // Back to the default: out of the URL. Pressing the chosen level again changes nothing.
      await user.click(level("Warn+"));
      expect(router.replace).toHaveBeenLastCalledWith("/", { scroll: false });
      followUrl(rerender);
      const calls = router.replace.mock.calls.length;
      await user.click(level("Warn+"));
      expect(router.replace.mock.calls).toHaveLength(calls);
    });

    test("one drone's view starts at Info+, and keeps Warn+ in the URL", async () => {
      const user = userEvent.setup();
      const { live } = await renderLive(<LogsPanel device="drn-0001" defaultLevel="info" />);
      expect(level("Info+")).toHaveAttribute("aria-checked", "true");
      expect(live.filter).toEqual({ drone_id: "drn-0001", severity: ["INFO", "WARN", "ERROR", "CRITICAL"] });
      await user.click(level("Warn+"));
      expect(router.replace).toHaveBeenLastCalledWith("/?severity=warn", { scroll: false });
    });

    test("defaultLevel sets where a view starts; without it, one drone's view starts at Info+; the old \"debug\" in a link reads as All", async () => {
      const { live, rerender } = await renderLive(<LogsPanel droneIds={[]} defaultLevel="err" />);
      expect(level("Error+")).toHaveAttribute("aria-checked", "true");
      expect(live.filter).toEqual({ severity: ["ERROR", "CRITICAL"] });
      rerender(view(<LogsPanel device="drn-0002" />));
      await waitFor(() => expect(live.filter).toEqual({ drone_id: "drn-0002", severity: ["INFO", "WARN", "ERROR", "CRITICAL"] }));
      expect(level("Info+")).toHaveAttribute("aria-checked", "true");
      location.searchParams = new URLSearchParams("severity=debug");
      rerender(view(<LogsPanel droneIds={[]} />));
      await waitFor(() => expect(level("All")).toHaveAttribute("aria-checked", "true"));
    });

    test("source goes to the server", async () => {
      const asked = stored();
      const user = userEvent.setup();
      const { live, rerender } = await renderLive();
      const group = screen.getByRole("radiogroup", { name: "Source" });
      await user.click(within(group).getByRole("radio", { name: "Kernel" }));
      followUrl(rerender);
      expect(within(group).getByRole("radio", { name: "Kernel" })).toHaveAttribute("aria-checked", "true");
      await waitFor(() => expect(live.filter).toEqual({ severity: ["WARN", "ERROR", "CRITICAL"], source: "kernel" }));
      await waitFor(() => expect(asked.at(-1)).toEqual({ severity: "WARN,ERROR,CRITICAL", source: "kernel", limit: "200" }));
      await user.click(within(group).getByRole("radio", { name: "Agent" }));
      followUrl(rerender);
      await waitFor(() => expect(live.filter).toEqual({ severity: ["WARN", "ERROR", "CRITICAL"], source: "agent" }));
    });

    test("locked to one drone, it shows only that drone's lines, ignores a device in the URL, and its device filter shows the drone and cannot be edited", async () => {
      location.searchParams = new URLSearchParams("device=drn-0002&severity=warn");
      const asked = stored();
      const { live } = await renderLive(<LogsPanel device="drn-0001" />);
      expect(live.filter).toEqual({ drone_id: "drn-0001", severity: ["WARN", "ERROR", "CRITICAL"] });
      expect(asked).toEqual([{ drone_id: "drn-0001", severity: "WARN,ERROR,CRITICAL", limit: "200" }]);
      const box = screen.getByRole("textbox", { name: "Filter by device or text" }); // plain text, read-only, muted, out of the tab order
      expect(box).toHaveValue("drn-0001");
      expect(box).toHaveAttribute("readonly");
      expect(box).toHaveAttribute("aria-readonly", "true");
      expect(box).toHaveAttribute("tabindex", "-1");
      expect(box).toHaveClass("bg-muted", "font-mono");
      expect(box).not.toHaveAttribute("list");
      // A filter change keeps the URL's severity and source, and drops its device.
      await userEvent.click(within(screen.getByRole("radiogroup", { name: "Source" })).getByRole("radio", { name: "Kernel" }));
      expect(router.replace).toHaveBeenLastCalledWith("/?severity=warn&source=kernel", { scroll: false });
    });

    test("filters in the URL apply from the start; other params are kept", async () => {
      location.searchParams = new URLSearchParams("status=online&severity=err&source=agent&device=drn-0002");
      const asked = stored();
      const user = userEvent.setup();
      const { live } = await renderLive();
      expect(live.filter).toEqual({ drone_id: "drn-0002", severity: ["ERROR", "CRITICAL"], source: "agent" });
      expect(asked).toEqual([{ drone_id: "drn-0002", severity: "ERROR,CRITICAL", source: "agent", limit: "200" }]);
      expect(screen.getByRole("combobox", { name: "Filter by device or text" })).toHaveValue("drn-0002");
      await user.click(within(screen.getByRole("radiogroup", { name: "Source" })).getByRole("radio", { name: "All" }));
      expect(router.replace).toHaveBeenLastCalledWith("/?status=online&severity=err&device=drn-0002", { scroll: false });
    });
  });

  describe("device search", () => {
    test("a known drone ID becomes a server filter once typing pauses for 250 ms", async () => {
      const user = userEvent.setup();
      const { live, rerender } = await renderLive();
      const box = screen.getByRole("combobox", { name: "Filter by device or text" });
      expect(box).toHaveAttribute("list");
      const options = document.getElementById(box.getAttribute("list") as string) as HTMLDataListElement;
      expect([...options.options].map((o) => o.value)).toEqual(["drn-0001", "drn-0002"]);

      await user.type(box, "drn-0002");
      expect(box).toHaveValue("drn-0002");
      expect(router.replace).not.toHaveBeenCalled(); // still typing
      await waitFor(() => expect(router.replace).toHaveBeenCalledExactlyOnceWith("/?device=drn-0002", { scroll: false }), { timeout: 1000 });
      followUrl(rerender);
      await waitFor(() => expect(live.filter).toEqual({ drone_id: "drn-0002", severity: ["WARN", "ERROR", "CRITICAL"] }));
    });

    test("a drone ID in the URL goes to the server at once; the drone list, when it comes, settles it", async () => {
      location.searchParams = new URLSearchParams("device=drn-0002");
      const asked = stored();
      const { server } = installFakeLiveServer(WS);
      const { rerender } = render(view(<LogsPanel />)); // the drone list has not loaded
      const live = new Live(server);
      await waitFor(() => expect(live.filter).toEqual({ drone_id: "drn-0002", severity: ["WARN", "ERROR", "CRITICAL"] }));
      await waitFor(() => expect(asked).toEqual([{ drone_id: "drn-0002", severity: "WARN,ERROR,CRITICAL", limit: "200" }]));
      const sent = server.received.length;

      rerender(view(<LogsPanel droneIds={["drn-0001", "drn-0002"]} />)); // a known drone: nothing changes
      await act(() => new Promise<void>((resolve) => setTimeout(resolve, 30)));
      expect(server.received).toHaveLength(sent);
      expect(asked).toHaveLength(1);
    });

    test("drone-shaped text the drone list does not know becomes a browser filter once it loads", async () => {
      location.searchParams = new URLSearchParams("device=drn-00");
      const asked = stored();
      const { server } = installFakeLiveServer(WS);
      const { rerender } = render(view(<LogsPanel />));
      const live = new Live(server);
      await waitFor(() => expect(live.filter).toEqual({ drone_id: "drn-00", severity: ["WARN", "ERROR", "CRITICAL"] }));
      rerender(view(<LogsPanel droneIds={["drn-0001"]} />));
      await waitFor(() => expect(live.filter).toEqual({ severity: ["WARN", "ERROR", "CRITICAL"] }));
      await waitFor(() => expect(asked.at(-1)).toEqual({ severity: "WARN,ERROR,CRITICAL", limit: "200" }));
      live.line(logLine("kept", { drone_id: "drn-0001" }));
      live.line(logLine("hidden", { drone_id: "drn-1001" }));
      await screen.findByText("kept");
      expect(screen.queryByText("hidden")).not.toBeInTheDocument();
    });

    test("text that is no drone ID filters in the browser from the start", async () => {
      location.searchParams = new URLSearchParams("device=drn 1");
      const { live } = await renderLive(<LogsPanel />);
      expect(live.filter).toEqual({ severity: ["WARN", "ERROR", "CRITICAL"] });
    });

    test("other text keeps the lines whose device or message contains it, in the browser, without resubscribing", async () => {
      const { live, rerender } = await renderLive();
      live.line(logLine("one", { drone_id: "drn-0001" }));
      live.line(logLine("two", { drone_id: "drn-0002" }));
      live.line(logLine("three", { drone_id: "drn-0102" }));
      await waitFor(() => expect(rows()).toHaveLength(3));
      const subscribes = live.server.received.length;

      location.searchParams = new URLSearchParams("device=DRN-00");
      rerender(view());
      await waitFor(() => expect(rows()).toHaveLength(2));
      expect(messages().join()).not.toContain("drn-0102");

      location.searchParams = new URLSearchParams("device=THREE");
      rerender(view());
      await waitFor(() => expect(rows()).toHaveLength(1));
      expect(messages()[0]).toContain("drn-0102");

      location.searchParams = new URLSearchParams("device=nothing");
      rerender(view());
      expect(await screen.findByText("No lines match.")).toBeInTheDocument();
      expect(live.server.received).toHaveLength(subscribes);
      live.skipped(3);
      expect(await screen.findByRole("separator", { name: "3 lines skipped" })).toBeInTheDocument(); // dividers always show
    });
  });

  describe("pause", () => {
    test("freezes the view and counts new lines exactly; resume appends them and jumps to the newest", async () => {
      const user = userEvent.setup();
      const { live } = await renderLive();
      for (let i = 0; i < 50; i++) live.line(logLine(`line ${i}`));
      await screen.findByText("line 49");

      await user.click(screen.getByRole("button", { name: "Pause" }));
      expect(await screen.findByText("Paused")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "0 new lines" })).toBeInTheDocument(); // the pill
      live.line(logLine("paused 1"));
      await waitFor(() => expect(pill()).toHaveTextContent("1 new line"));
      for (let i = 2; i <= 30; i++) live.line(logLine(`paused ${i}`));
      await waitFor(() => expect(pill()).toHaveTextContent("30 new lines"));
      expect(screen.queryByText("paused 30")).not.toBeInTheDocument();
      expect(rows().at(-1)).toHaveTextContent("line 49");

      act(() => {
        screen.getByRole("region", { name: "Log lines, scrollable" }).scrollTop = 0; // reading old lines
      });
      await user.click(screen.getByRole("button", { name: "Resume" }));
      expect(await screen.findByRole("button", { name: "Pause" })).toBeInTheDocument();
      expect(screen.getByText("Streaming")).toBeInTheDocument();
      expect(await screen.findByText("paused 30")).toBeInTheDocument();
      expect(screen.queryByText(/new line/)).not.toBeInTheDocument();
    });

    test("the pill resumes too", async () => {
      const user = userEvent.setup();
      const { live } = await renderLive();
      await user.click(screen.getByRole("button", { name: "Pause" }));
      live.line(logLine("while paused"));
      await waitFor(() => expect(pill()).toHaveTextContent("1 new line"));
      await user.click(pill());
      expect(await screen.findByText("while paused")).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: /new line/ })).not.toBeInTheDocument();
    });
  });

  describe("collapse", () => {
    test("collapses to one bar with a summary of the last 5 minutes, and expands again", async () => {
      vi.useFakeTimers({ toFake: ["Date"], now: new Date("2026-12-08T12:04:00Z") });
      try {
        const user = userEvent.setup();
        const { live } = await renderLive();
        const toggle = screen.getByRole("button", { name: "Logs" });
        expect(toggle).toHaveAttribute("aria-expanded", "true");
        live.line(logLine("hot", { level: "CRITICAL" }));
        live.line(logLine("warm", { level: "WARN" }));
        live.line(logLine("warm too", { level: "WARN" }));
        live.line(logLine("fine"));
        live.line(logLine("old", { timestamp: "2026-12-08T11:00:00.000Z" })); // outside the window
        await waitFor(() => expect(rows()).toHaveLength(5));

        await user.click(toggle);
        expect(toggle).toHaveAttribute("aria-expanded", "false");
        expect(screen.queryByRole("list", { name: "Log lines" })).not.toBeInTheDocument();
        expect(screen.queryByRole("radiogroup", { name: "Level" })).not.toBeInTheDocument();
        expect(screen.getByText("Last 5 min: 1 critical · 2 warn · 1 info")).toBeInTheDocument();
        expect(screen.getByText("Streaming")).toBeInTheDocument(); // still subscribed
        live.line(logLine("meanwhile", { level: "ERROR" }));
        await waitFor(() => expect(screen.getByText("Last 5 min: 1 critical · 1 error · 2 warn · 1 info")).toBeInTheDocument());

        await user.click(screen.getByRole("button", { name: "Expand" }));
        expect(toggle).toHaveAttribute("aria-expanded", "true");
        expect(await screen.findByText("meanwhile")).toBeInTheDocument();
        expect(rows()).toHaveLength(6);
      } finally {
        vi.useRealTimers();
      }
    });

    test("starts collapsed when asked, saying so when no line is recent", async () => {
      await renderLive(<LogsPanel droneIds={[]} defaultCollapsed />);
      expect(screen.getByRole("button", { name: "Logs" })).toHaveAttribute("aria-expanded", "false");
      expect(screen.getByText("Last 5 min: no lines")).toBeInTheDocument();
      expect(screen.queryByRole("list", { name: "Log lines" })).not.toBeInTheDocument();
    });

    test("summarize counts lines by level within the window", () => {
      const lines = new LogBuffer<LogItem>(10);
      const at = (s: number, level: LogEntry["level"]): LogEntry => ({ ...logLine("m", { level, timestamp: `2026-12-08T12:00:${String(s).padStart(2, "0")}.000Z` }), id: s });
      lines.push(at(1, "DEBUG"));
      lines.push(at(2, "UNKNOWN"));
      lines.push({ id: 3, skipped: 4 });
      lines.push(at(30, "INFO"));
      const now = Date.parse("2026-12-08T12:00:40Z");
      expect(summarize(lines, now, 60_000)).toBe("Last 1 min: 1 info · 2 debug");
      expect(summarize(lines, now, 15_000)).toBe("Last 0 min: 1 info");
    });
  });

  describe("docked", () => {
    /** The controls and lines the panel shows, whatever its container. */
    const controls = () => ({
      level: within(levelGroup()).getAllByRole("radio").map((r) => r.textContent),
      source: within(screen.getByRole("radiogroup", { name: "Source" })).getAllByRole("radio").map((r) => r.textContent),
      filter: screen.getByLabelText("Filter by device or text").getAttribute("placeholder"),
      pause: screen.getByRole("button", { name: "Pause" }).textContent,
      lines: messages(),
    });

    test("docked and inline render the same controls and lines; only the container differs", async () => {
      const { live, rerender } = await renderLive(<LogsPanel droneIds={[]} />);
      live.line(logLine("one"));
      live.line(logLine("two", { level: "WARN" }));
      await waitFor(() => expect(rows()).toHaveLength(2));
      const inlinePanel = screen.getByRole("region", { name: "Logs" });
      expect(inlinePanel).toHaveAttribute("data-variant", "inline");
      expect(inlinePanel).toHaveClass("rounded-xl");
      expect(inlinePanel).not.toHaveClass("fixed");
      expect(document.querySelector("[data-slot=logs-dock-spacer]")).toBeNull();
      const expected = controls();
      expect(expected.lines).toEqual([expect.stringContaining("one"), expect.stringContaining("two")]);

      rerender(view(<LogsPanel variant="docked" droneIds={[]} />));
      const dockedPanel = screen.getByRole("region", { name: "Logs" });
      expect(dockedPanel).toHaveAttribute("data-variant", "docked");
      expect(dockedPanel).toHaveClass("fixed", "bottom-0", "rounded-none");
      expect(dockedPanel).not.toHaveClass("rounded-xl");
      expect(document.querySelector("[data-slot=logs-dock-spacer]")).not.toBeNull();
      expect(controls()).toEqual(expected);
      expect(screen.getByRole("region", { name: "Log lines, scrollable" }).style.height).toBe("360px"); // as tall as inline
    });

    test("the docked panel starts open, closes to a bar with Open logs, and the browser remembers the state across visits", async () => {
      const user = userEvent.setup();
      const { live, rerender } = await renderLive(<LogsPanel variant="docked" droneIds={[]} />);
      const toggle = () => screen.getByRole("button", { name: "Logs" });
      expect(toggle()).toHaveAttribute("aria-expanded", "true"); // open until closed, so the dashboard shows the live lines at once
      expect(toggle().querySelector("svg")).toHaveClass("rotate-90");
      expect(localStorage.getItem("logs-dock")).toBeNull(); // nothing chosen yet
      live.line(logLine("first"));
      expect((await screen.findByRole("region", { name: "Log lines, scrollable" })).style.height).toBe("360px"); // the inline list's height

      await user.click(toggle());
      expect(toggle()).toHaveAttribute("aria-expanded", "false");
      expect(toggle().querySelector("svg")).toHaveClass("-rotate-90"); // the list opens upward
      expect(localStorage.getItem("logs-dock")).toBe("closed");
      expect(screen.queryByRole("list", { name: "Log lines" })).not.toBeInTheDocument();
      expect(screen.getByText(/^Last 5 min: /)).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Expand" })).not.toBeInTheDocument();
      expect(screen.getByText("Streaming")).toBeInTheDocument(); // subscribed all the same

      // Leave the page and come back.
      rerender(view(null));
      expect(screen.queryByRole("region", { name: "Logs" })).not.toBeInTheDocument();
      rerender(view(<LogsPanel variant="docked" droneIds={[]} />));
      expect(toggle()).toHaveAttribute("aria-expanded", "false"); // as left
      await user.click(screen.getByRole("button", { name: "Open logs" }));
      expect(toggle()).toHaveAttribute("aria-expanded", "true");
      expect(localStorage.getItem("logs-dock")).toBe("open");
    });

    test("the inline panel ignores the remembered dock state", async () => {
      localStorage.setItem("logs-dock", "closed"); // the dock was closed and remembered so
      const { live } = await renderLive(<LogsPanel droneIds={[]} />);
      expect(screen.getByRole("button", { name: "Logs" })).toHaveAttribute("aria-expanded", "true");
      live.line(logLine("inline"));
      expect((await screen.findByRole("region", { name: "Log lines, scrollable" })).style.height).toBe("360px");
    });

    test("a spacer in the page is as tall as the dock, and so is the page's scroll padding; both follow it as it changes", async () => {
      let dockHeight = 333;
      const observers: ResizeObserverCallback[] = [];
      vi.stubGlobal(
        "ResizeObserver",
        class {
          constructor(cb: ResizeObserverCallback) {
            observers.push(cb);
          }
          observe() {}
          unobserve() {}
          disconnect() {}
        },
      );
      const offsetHeight = vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockImplementation(function (this: HTMLElement) {
        return this.dataset.slot === "logs-panel" ? dockHeight : 0;
      });
      try {
        const { rerender } = await renderLive(<LogsPanel variant="docked" droneIds={[]} />);
        const spacer = document.querySelector("[data-slot=logs-dock-spacer]");
        expect(spacer).toHaveStyle({ height: "333px" });
        expect(document.documentElement.style.scrollPaddingBottom).toBe("333px"); // so nothing scrolled into view lands under the dock
        dockHeight = 52; // the bar alone
        act(() => observers.forEach((cb) => cb([], {} as ResizeObserver)));
        expect(spacer).toHaveStyle({ height: "52px" });
        expect(document.documentElement.style.scrollPaddingBottom).toBe("52px");
        rerender(view(<LogsPanel droneIds={[]} />)); // inline: no dock, no padding
        expect(document.documentElement.style.scrollPaddingBottom).toBe("");
      } finally {
        vi.unstubAllGlobals();
        offsetHeight.mockRestore();
      }
    });
  });

  test("on a phone the rows are taller, with the message under the rest", async () => {
    setViewportWidth(390);
    const { live } = await renderLive();
    live.line(logLine("wrapped"));
    await waitFor(() => expect(rows()).toHaveLength(1));
    expect(rows()[0]).toHaveStyle({ height: `${LOG_ROW_HEIGHT_NARROW}px` });
    expect(screen.getByRole("button", { name: "wrapped" })).toHaveClass("basis-full");
    setViewportWidth(1024);
    await waitFor(() => expect(rows()[0]).toHaveStyle({ height: `${LOG_ROW_HEIGHT}px` }));
  });

  test("the device on a line links to its drone", async () => {
    const { live } = await renderLive();
    live.line(logLine("hello", { drone_id: "drn-0002" }));
    await waitFor(() => expect(rows()).toHaveLength(1));
    expect(within(rows()[0]).getByRole("link", { name: "drn-0002" })).toHaveAttribute("href", "/drones/drn-0002");
  });

  test("scrolling up pauses the view; the pill counts the new lines, then resumes and jumps to the newest", async () => {
    const user = userEvent.setup();
    const { live } = await renderLive();
    for (let i = 0; i < 100; i++) live.line(logLine(`line ${i}`));
    await screen.findByText("line 99");
    expect(screen.queryByRole("button", { name: /new line/ })).not.toBeInTheDocument();

    act(() => {
      screen.getByRole("region", { name: "Log lines, scrollable" }).scrollTop = 0;
    });
    expect(await screen.findByText("Paused")).toBeInTheDocument();
    live.line(logLine("line 100"));
    await waitFor(() => expect(pill()).toHaveTextContent("1 new line"));
    expect(screen.getByText("line 0")).toBeInTheDocument();
    expect(screen.queryByText("line 100")).not.toBeInTheDocument();

    await user.click(pill());
    expect(await screen.findByText("line 100")).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole("button", { name: /new line/ })).not.toBeInTheDocument());
    expect(screen.getByText("Streaming")).toBeInTheDocument();
  });

  test("selecting a line to read pauses the view as scrolling up does; the pill resumes and jumps to the newest", async () => {
    const user = userEvent.setup();
    const { live } = await renderLive();
    for (let i = 0; i < 100; i++) live.line(logLine(`line ${i}`));
    await screen.findByText("line 99");
    await user.click(screen.getByRole("button", { name: /line 99/ }));
    expect(screen.getByRole("complementary", { name: "Log line" })).toBeInTheDocument();
    expect(await screen.findByText("Paused")).toBeInTheDocument();
    live.line(logLine("line 100"));
    await waitFor(() => expect(pill()).toHaveTextContent("1 new line"));
    expect(screen.queryByText("line 100")).not.toBeInTheDocument();

    await user.click(pill());
    expect(await screen.findByText("line 100")).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole("button", { name: /new line/ })).not.toBeInTheDocument());
    expect(screen.getByText("Streaming")).toBeInTheDocument();
    expect(screen.getByRole("complementary", { name: "Log line" })).toBeInTheDocument(); // still open to read
  });

  test("pauses the subscription while the tab is hidden; on return it resubscribes and backfills", async () => {
    const asked = stored();
    let state: DocumentVisibilityState = "visible";
    vi.spyOn(document, "visibilityState", "get").mockImplementation(() => state);
    const { live } = await renderLive();
    const first = live.sub;

    state = "hidden";
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await waitFor(() => expect(live.server.received.at(-1)).toEqual({ type: "unsubscribe", sub: first }));

    state = "visible";
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await waitFor(() => expect(live.sub).not.toBe(first));
    await waitFor(() => expect(asked).toHaveLength(2));
  });

  test("a gap in seq adds a divider in place, keeping the lines, the pause and the scroll position", async () => {
    const asked = stored();
    const user = userEvent.setup();
    const { live } = await renderLive();
    for (let i = 0; i < 100; i++) live.line(logLine(`line ${i}`));
    await screen.findByText("line 99");
    act(() => {
      screen.getByRole("region", { name: "Log lines, scrollable" }).scrollTop = 0; // pauses by itself
    });
    await screen.findByText("line 0");
    await screen.findByText("Paused");

    live.lose();
    live.line(logLine("after gap"));
    live.line(logLine("next"));
    await waitFor(() => expect(pill()).toHaveTextContent("2 new lines"));
    expect(screen.getByText("line 0")).toBeInTheDocument(); // still where the user was
    expect(asked).toHaveLength(1); // no reload

    await user.click(screen.getByRole("button", { name: "Resume" }));
    expect(await screen.findByRole("separator", { name: GAP_NOTICE })).toBeInTheDocument();
    expect(screen.getByText("next")).toBeInTheDocument();
  });

  test("a resync from the server is treated like a gap", async () => {
    const asked = stored();
    const { live } = await renderLive();
    live.line(logLine("before"));
    await screen.findByText("before");
    live.send({ type: "resync", sub: live.sub, stream: "logs" });
    expect(await screen.findByRole("separator", { name: GAP_NOTICE })).toBeInTheDocument();
    expect(screen.getByText("before")).toBeInTheDocument();
    expect(asked).toHaveLength(1);
  });

  test("lines that arrive right after a reconnect wait for the backfill rather than vanish", async () => {
    const asked = stored([logLine("stored")]);
    const { live } = await renderLive();
    live.line(logLine("before"));
    await screen.findByText("before");
    live.server.disconnectAll();
    // The first message on the new connection, as soon as it subscribes.
    await waitFor(() => expect(live.server.received.filter((m) => (m as { type: string }).type === "subscribe")).toHaveLength(2), { timeout: 3000 });
    const fresh = new Live(live.server);
    fresh.line(logLine("first after reconnect"));
    await waitFor(() => expect(asked).toHaveLength(2));
    await screen.findByText("first after reconnect");
    expect(messages().map((m) => m?.replace(/^.*INFO/, ""))).toEqual([RECONNECT_NOTICE, "stored", "first after reconnect"]);
    expect(screen.queryByText("before")).not.toBeInTheDocument();
  });

  test("a reconnect reloads, with a divider before the backfilled lines", async () => {
    const asked = stored([logLine("stored")]);
    const { live } = await renderLive();
    live.line(logLine("before"));
    await screen.findByText("before");
    live.server.disconnectAll();
    await waitFor(() => expect(asked).toHaveLength(2), { timeout: 3000 });
    await waitFor(() => expect(screen.queryByText("before")).not.toBeInTheDocument());
    await waitFor(() => expect(rows()).toHaveLength(2));
    expect(within(rows()[0]).getByRole("separator", { name: RECONNECT_NOTICE })).toBeInTheDocument();
    expect(rows()[1]).toHaveTextContent("stored");
  });

  test("a malformed log message is dropped, and the view keeps working", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    const { live } = await renderLive();
    live.send({ type: "event", sub: live.sub, stream: "logs", data: { ...logLine("bad"), timestamp: undefined } });
    live.send({ type: "event", sub: live.sub, stream: "logs", data: null });
    live.line(logLine("good"));
    await screen.findByText("good");
    expect(rows()).toHaveLength(1);
    expect(warn).toHaveBeenCalledOnce();
    warn.mockRestore();
  });

  test("if the view fails to render, a panel offers a reload instead of a broken page", async () => {
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});
    const reload = vi.fn();
    vi.spyOn(window, "location", "get").mockReturnValue({ ...window.location, reload });
    const user = userEvent.setup();
    msw.use(
      http.get(`${API_URL}/api/logs`, () => HttpResponse.json({ lines: [logLine("x"), { not: "a line" }], next_before: null })),
    );
    const { server } = installFakeLiveServer(WS);
    render(view());
    // It subscribes; the failed render then tears the view down, which may
    // already have unsubscribed by the time this looks.
    await waitFor(() => expect((server.received as { type: string }[]).some((m) => m.type === "subscribe")).toBe(true));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Something went wrong in the live log view.");
    expect(screen.getByRole("heading", { name: "Logs" })).toBeInTheDocument();
    expect(screen.getByRole("status", { name: "Connection" })).toBeInTheDocument(); // the rest of the page lives
    await user.click(within(alert).getByRole("button", { name: "Reload" }));
    expect(reload).toHaveBeenCalledOnce();
    errors.mockRestore();
  });

  test("hidden by Activity, it ends its subscription and subscribes again when shown", async () => {
    const { server } = installFakeLiveServer(WS);
    const page = (mode: "visible" | "hidden") => (
      <StrictMode>
        {view(
          <Activity mode={mode}>
            <LogsPanel />
          </Activity>,
        )}
      </StrictMode>
    );
    const live = new Live(server);
    const { rerender } = render(page("visible"));
    await waitFor(() => expect(() => live.sub).not.toThrow());
    const first = live.sub;
    rerender(page("hidden"));
    await waitFor(() => expect(() => live.sub).toThrow());
    expect(server.connections).toBe(1); // the app's socket stays up
    rerender(page("visible"));
    await waitFor(() => expect(live.sub).not.toBe(first));
  });

  // Real waits for each simulated second, and axe: slow on a loaded machine.
  describe("skipping", { timeout: 20_000 }, () => {
    /**
     * One second of stream: n lines and a skipped marker for skip lines, then
     * the clock moves on a second. That also runs the view's animation
     * frames, which jsdom drives from the setInterval these tests fake.
     */
    async function second(live: Live, n: number, skip = 0) {
      for (let i = 0; i < n; i++) live.line(logLine(`line ${i}`));
      if (skip) live.skipped(skip);
      await act(() => new Promise<void>((resolve) => setTimeout(resolve, 20))); // delivered
      await act(() => vi.advanceTimersByTimeAsync(1000));
    }
    const dividers = () => screen.queryAllByRole("separator", { name: /lines skipped$/ });
    const rateLine = () => screen.queryByText(/^Live rate/);
    /** Waits, on real timeouts (up to 5 s), until done holds: waitFor polls on setInterval, which these tests own. */
    async function until(done: () => boolean) {
      for (const end = performance.now() + 5000; !done() && performance.now() < end; ) await act(() => new Promise<void>((resolve) => setTimeout(resolve, 10)));
      expect(done()).toBe(true);
    }
    /** The fleet view, live, on a clock that moves only when a test moves it. */
    async function renderClocked() {
      const { server } = installFakeLiveServer(WS);
      const result = render(view());
      await until(() => server.received.length === 1 && screen.queryByText("Loading earlier lines…") === null);
      return { live: new Live(server), ...result };
    }

    beforeEach(() => {
      vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"], now: new Date("2026-12-09T12:00:00Z") });
      return () => vi.useRealTimers();
    });

    test("bursts show as dividers, with no rate line", async () => {
      const { live } = await renderClocked();
      await second(live, 2, 40);
      await second(live, 2);
      await second(live, 2);
      await second(live, 2, 60);
      await second(live, 2);
      expect(dividers().map((d) => d.getAttribute("aria-label"))).toEqual(["40 lines skipped", "60 lines skipped"]);
      expect(rateLine()).toBeNull();
    });

    test("continuous skipping shows one rate line instead of dividers, updated each second; dividers return after it", async () => {
      const { live, container } = await renderClocked();
      await second(live, 2, 98);
      await second(live, 2, 98);
      await second(live, 2, 98);
      // Markers in 3 of the last 5 seconds: 300 lines over 5 s, 6 of them sent.
      expect(rateLine()).toHaveTextContent("Live rate ~60 lines/s, showing 1/s; narrow the filter to see every line");
      const shown = dividers().length;
      await second(live, 2, 98);
      await second(live, 2, 98);
      expect(dividers()).toHaveLength(shown); // no new divider while it lasts
      expect(rateLine()).toHaveTextContent("Live rate ~100 lines/s, showing 2/s");
      expect(await axe(container)).toHaveNoViolations();

      // Skipping stops: once fewer than 3 of the last 5 seconds had markers, the line goes.
      for (let i = 0; i < 3; i++) await second(live, 2);
      expect(rateLine()).toBeNull();
      await second(live, 0, 5); // its frames run on the fake clock: jsdom drives them from setInterval
      expect(screen.getByRole("separator", { name: "5 lines skipped" })).toBeInTheDocument();
    });
  });

  test("has no accessibility violations, paused with lines", async () => {
    const user = userEvent.setup();
    const { live, container } = await renderLive();
    live.line(logLine("boot ok"));
    live.skipped(2);
    live.line(logLine("late", { late: true }));
    await waitFor(() => expect(rows()).toHaveLength(3));
    await user.click(screen.getByRole("button", { name: "Pause" }));
    expect(await axe(container)).toHaveNoViolations();
  });
});

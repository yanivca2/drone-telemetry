import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { Activity, type ReactNode, StrictMode } from "react";
import { beforeEach, describe, expect, test, vi } from "vitest";
import { axe } from "vitest-axe";

import { API_URL } from "@/lib/config";
import type { LogLine } from "@/lib/live";
import { LiveSocketProvider } from "@/lib/liveSocket";
import { type FakeLiveServer, installFakeLiveServer } from "@/test/fakeLiveServer";
import { server as msw } from "@/test/msw/server";
import { location, router } from "@/test/navigation";
import { installScrollBox } from "@/test/scrollBox";

import { ConnectionBadge } from "../common/ConnectionBadge";
import { GAP_NOTICE, LiveLogView, RECONNECT_NOTICE } from "./LiveLogView";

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

function view(node: ReactNode = <LiveLogView droneIds={["drn-0001", "drn-0002"]} />) {
  return (
    <LiveSocketProvider url={WS}>
      <ConnectionBadge />
      {node}
    </LiveSocketProvider>
  );
}

async function renderLive(node?: ReactNode) {
  const { server } = installFakeLiveServer(WS);
  const result = render(view(node));
  await screen.findByText("Live");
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

beforeEach(() => installScrollBox(600));

describe("LiveLogView", () => {
  test("shows the backfill oldest first, then live lines from the socket", async () => {
    location.searchParams = new URLSearchParams("severity=all");
    const asked = stored([logLine("stored 2"), logLine("stored 1")]);
    const { live } = await renderLive();
    expect(screen.getByRole("heading", { name: "Live logs" })).toBeInTheDocument();
    expect(asked).toEqual([{ limit: "200" }]);
    expect(live.filter).toBeUndefined(); // All, both sources, no device: no filter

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
      // Fleet-wide, the view starts at Warn, with nothing in the URL.
      const group = screen.getByRole("group", { name: "Minimum severity" });
      expect(within(group).getByRole("button", { name: "Warn" })).toHaveAttribute("aria-pressed", "true");
      expect(live.filter).toEqual({ severity: ["WARN", "ERROR", "CRITICAL"] });
      expect(asked).toEqual([{ severity: "WARN,ERROR,CRITICAL", limit: "200" }]);
      live.line(logLine("before", { level: "WARN" }));
      await screen.findByText("before");

      await user.click(within(group).getByRole("button", { name: "All" }));
      expect(router.replace).toHaveBeenLastCalledWith("/?severity=all", { scroll: false });
      followUrl(rerender);
      expect(within(group).getByRole("button", { name: "All" })).toHaveAttribute("aria-pressed", "true");
      await waitFor(() => expect(live.filter).toBeUndefined());
      await waitFor(() => expect(asked.at(-1)).toEqual({ limit: "200" }));
      await waitFor(() => expect(screen.queryByText("before")).not.toBeInTheDocument());

      await user.click(within(group).getByRole("button", { name: "Critical" }));
      followUrl(rerender);
      await waitFor(() => expect(live.filter).toEqual({ severity: ["ERROR", "CRITICAL"] }));
      await user.click(within(group).getByRole("button", { name: "Info" }));
      followUrl(rerender);
      await waitFor(() => expect(live.filter).toEqual({ severity: ["INFO", "WARN", "ERROR", "CRITICAL"] }));
      // Back to the default: out of the URL.
      await user.click(within(group).getByRole("button", { name: "Warn" }));
      expect(router.replace).toHaveBeenLastCalledWith("/", { scroll: false });
    });

    test("one drone's view starts at All, and keeps Warn in the URL", async () => {
      const user = userEvent.setup();
      const { live } = await renderLive(<LiveLogView droneId="drn-0001" />);
      const group = screen.getByRole("group", { name: "Minimum severity" });
      expect(within(group).getByRole("button", { name: "All" })).toHaveAttribute("aria-pressed", "true");
      expect(live.filter).toEqual({ drone_id: "drn-0001" });
      await user.click(within(group).getByRole("button", { name: "Warn" }));
      expect(router.replace).toHaveBeenLastCalledWith("/?severity=warn", { scroll: false });
    });

    test("source goes to the server", async () => {
      location.searchParams = new URLSearchParams("severity=all");
      const asked = stored();
      const user = userEvent.setup();
      const { live, rerender } = await renderLive();
      const group = screen.getByRole("group", { name: "Source" });
      await user.click(within(group).getByRole("button", { name: "Kernel" }));
      followUrl(rerender);
      await waitFor(() => expect(live.filter).toEqual({ source: "kernel" }));
      await waitFor(() => expect(asked.at(-1)).toEqual({ source: "kernel", limit: "200" }));
      await user.click(within(group).getByRole("button", { name: "Agent" }));
      followUrl(rerender);
      await waitFor(() => expect(live.filter).toEqual({ source: "agent" }));
    });

    test("locked to one drone, it shows only that drone's lines, ignores a device in the URL and offers no device search", async () => {
      location.searchParams = new URLSearchParams("device=drn-0002&severity=warn");
      const asked = stored();
      const { live } = await renderLive(<LiveLogView droneId="drn-0001" />);
      expect(live.filter).toEqual({ drone_id: "drn-0001", severity: ["WARN", "ERROR", "CRITICAL"] });
      expect(asked).toEqual([{ drone_id: "drn-0001", severity: "WARN,ERROR,CRITICAL", limit: "200" }]);
      expect(screen.queryByRole("combobox", { name: "Filter logs by device" })).not.toBeInTheDocument();
      // A filter change keeps the URL's severity and source, and drops its device.
      await userEvent.click(within(screen.getByRole("group", { name: "Source" })).getByRole("button", { name: "Kernel" }));
      expect(router.replace).toHaveBeenLastCalledWith("/?severity=warn&source=kernel", { scroll: false });
    });

    test("filters in the URL apply from the start; other params are kept", async () => {
      location.searchParams = new URLSearchParams("status=online&severity=critical&source=agent&device=drn-0002");
      const asked = stored();
      const user = userEvent.setup();
      const { live } = await renderLive();
      expect(live.filter).toEqual({ drone_id: "drn-0002", severity: ["ERROR", "CRITICAL"], source: "agent" });
      expect(asked).toEqual([{ drone_id: "drn-0002", severity: "ERROR,CRITICAL", source: "agent", limit: "200" }]);
      expect(screen.getByRole("combobox", { name: "Filter logs by device" })).toHaveValue("drn-0002");
      await user.click(within(screen.getByRole("group", { name: "Source" })).getByRole("button", { name: "All" }));
      expect(router.replace).toHaveBeenLastCalledWith("/?status=online&severity=critical&device=drn-0002", { scroll: false });
    });
  });

  describe("device search", () => {
    test("a known drone ID becomes a server filter once typing pauses for 250 ms", async () => {
      location.searchParams = new URLSearchParams("severity=all");
      const user = userEvent.setup();
      const { live, rerender } = await renderLive();
      const box = screen.getByRole("combobox", { name: "Filter logs by device" });
      expect(box).toHaveAttribute("list");
      const options = document.getElementById(box.getAttribute("list") as string) as HTMLDataListElement;
      expect([...options.options].map((o) => o.value)).toEqual(["drn-0001", "drn-0002"]);

      await user.type(box, "drn-0002");
      expect(box).toHaveValue("drn-0002");
      expect(router.replace).not.toHaveBeenCalled(); // still typing
      await waitFor(() => expect(router.replace).toHaveBeenCalledExactlyOnceWith("/?severity=all&device=drn-0002", { scroll: false }), { timeout: 1000 });
      followUrl(rerender);
      await waitFor(() => expect(live.filter).toEqual({ drone_id: "drn-0002" }));
    });

    test("a drone ID in the URL goes to the server at once; the drone list, when it comes, settles it", async () => {
      location.searchParams = new URLSearchParams("severity=all&device=drn-0002");
      const asked = stored();
      const { server } = installFakeLiveServer(WS);
      const { rerender } = render(view(<LiveLogView />)); // the drone list has not loaded
      const live = new Live(server);
      await waitFor(() => expect(live.filter).toEqual({ drone_id: "drn-0002" }));
      await waitFor(() => expect(asked).toEqual([{ drone_id: "drn-0002", limit: "200" }]));
      const sent = server.received.length;

      rerender(view(<LiveLogView droneIds={["drn-0001", "drn-0002"]} />)); // a known drone: nothing changes
      await act(() => new Promise<void>((resolve) => setTimeout(resolve, 30)));
      expect(server.received).toHaveLength(sent);
      expect(asked).toHaveLength(1);
    });

    test("drone-shaped text the drone list does not know becomes a browser filter once it loads", async () => {
      location.searchParams = new URLSearchParams("severity=all&device=drn-00");
      const asked = stored();
      const { server } = installFakeLiveServer(WS);
      const { rerender } = render(view(<LiveLogView />));
      const live = new Live(server);
      await waitFor(() => expect(live.filter).toEqual({ drone_id: "drn-00" }));
      rerender(view(<LiveLogView droneIds={["drn-0001"]} />));
      await waitFor(() => expect(live.filter).toBeUndefined());
      await waitFor(() => expect(asked.at(-1)).toEqual({ limit: "200" }));
      live.line(logLine("kept", { drone_id: "drn-0001" }));
      live.line(logLine("hidden", { drone_id: "drn-1001" }));
      await screen.findByText("kept");
      expect(screen.queryByText("hidden")).not.toBeInTheDocument();
    });

    test("text that is no drone ID filters in the browser from the start", async () => {
      location.searchParams = new URLSearchParams("severity=all&device=drn 1");
      const { live } = await renderLive(<LiveLogView />);
      expect(live.filter).toBeUndefined();
    });

    test("other text filters the lines in the browser, without resubscribing", async () => {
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
      expect(await screen.findByText("0 new lines")).toBeInTheDocument();
      live.line(logLine("paused 1"));
      await waitFor(() => expect(screen.getByText("1 new line")).toBeInTheDocument());
      for (let i = 2; i <= 30; i++) live.line(logLine(`paused ${i}`));
      await waitFor(() => expect(screen.getByText("30 new lines")).toBeInTheDocument());
      expect(screen.queryByText("paused 30")).not.toBeInTheDocument();
      expect(rows().at(-1)).toHaveTextContent("line 49");

      act(() => {
        screen.getByRole("region", { name: "Log lines, scrollable" }).scrollTop = 0; // reading old lines
      });
      await user.click(screen.getByRole("button", { name: "Resume" }));
      expect(await screen.findByRole("button", { name: "Pause" })).toBeInTheDocument();
      expect(await screen.findByText("paused 30")).toBeInTheDocument();
      expect(screen.queryByText(/new line/)).not.toBeInTheDocument();
    });
  });

  test("scrolled up, it offers Jump to latest, which follows again", async () => {
    const user = userEvent.setup();
    const { live } = await renderLive();
    for (let i = 0; i < 100; i++) live.line(logLine(`line ${i}`));
    await screen.findByText("line 99");
    expect(screen.queryByRole("button", { name: "Jump to latest" })).not.toBeInTheDocument();

    act(() => {
      screen.getByRole("region", { name: "Log lines, scrollable" }).scrollTop = 0;
    });
    const jump = await screen.findByRole("button", { name: "Jump to latest" });
    live.line(logLine("line 100"));
    await waitFor(() => expect(screen.getByText("line 0")).toBeInTheDocument());
    expect(screen.queryByText("line 100")).not.toBeInTheDocument();

    await user.click(jump);
    expect(await screen.findByText("line 100")).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole("button", { name: "Jump to latest" })).not.toBeInTheDocument());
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
      screen.getByRole("region", { name: "Log lines, scrollable" }).scrollTop = 0;
    });
    await screen.findByText("line 0");
    await user.click(screen.getByRole("button", { name: "Pause" }));

    live.lose();
    live.line(logLine("after gap"));
    live.line(logLine("next"));
    await waitFor(() => expect(screen.getByText("2 new lines")).toBeInTheDocument());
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
    expect(screen.getByRole("heading", { name: "Live logs" })).toBeInTheDocument();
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
            <LiveLogView />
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

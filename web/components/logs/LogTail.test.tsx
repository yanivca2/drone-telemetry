import { act, render, screen, within } from "@testing-library/react";
import { Profiler, createRef } from "react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, test, vi } from "vitest";
import { axe } from "vitest-axe";

import type { LogEntry } from "@/lib/live";
import { LogBuffer } from "@/lib/logBuffer";
import { type LogItem, isLine } from "@/lib/logFeed";
import { installScrollBox } from "@/test/scrollBox";

import { LOG_ROW_HEIGHT, LOG_ROW_HEIGHT_NARROW } from "./LogRow";
import { LogTail, type LogTailHandle } from "./LogTail";

let nextId = 0;
function line(message: string, extra: Partial<LogEntry> = {}): LogEntry {
  const id = nextId++;
  return {
    id, drone_id: "drn-0001", boot_id: "b1", seq: id, source: "kernel", level: "INFO",
    timestamp: "2026-12-08T12:00:01.250Z", error_code: 0, flow_id: id, message, ...extra,
  };
}

/** Waits for the next animation frame, when the tail picks up buffer changes. */
const frame = () => act(() => new Promise<void>((resolve) => requestAnimationFrame(() => resolve())));
const rows = () => within(screen.getByRole("list", { name: "Log lines" })).getAllByRole("listitem");
const scroller = () => screen.getByRole("region", { name: "Log lines, scrollable" });

beforeEach(() => installScrollBox(600));

describe("LogTail", () => {
  test("waits for lines, then shows them oldest first at one row per line", async () => {
    const buffer = new LogBuffer<LogEntry>();
    render(<LogTail buffer={buffer} />);
    expect(screen.getByText("Waiting for log lines…")).toBeInTheDocument();

    buffer.push(line("boot ok"));
    buffer.push(line("dma timeout", { level: "ERROR", source: "agent" }));
    await frame();

    const [first, second] = rows();
    expect(first).toHaveTextContent("12:00:01.250drn-0001kernelINFOboot ok");
    expect(second).toHaveTextContent("12:00:01.250drn-0001agentERRORdma timeout");
    expect(second).toHaveAttribute("aria-posinset", "2");
    expect(second).toHaveAttribute("aria-setsize", "2");
    expect(second).toHaveStyle({ height: `${LOG_ROW_HEIGHT}px` });
  });

  test("colours each level: DEBUG and UNKNOWN muted, WARN amber, ERROR red text, CRITICAL a red row with a left accent", async () => {
    const buffer = new LogBuffer<LogEntry>();
    buffer.push(line("overheat", { level: "CRITICAL" }));
    buffer.push(line("odd", { level: "UNKNOWN" }));
    buffer.push(line("trace", { level: "DEBUG" }));
    buffer.push(line("hot", { level: "WARN" }));
    buffer.push(line("broken", { level: "ERROR" }));
    buffer.push(line("fine", { level: "INFO" }));
    render(<LogTail buffer={buffer} />);
    const row = (level: string) => screen.getByText(level).parentElement!;
    expect(screen.getByText("CRITICAL")).toHaveClass("text-status-critical", "font-semibold");
    expect(row("CRITICAL")).toHaveClass("bg-status-critical/10");
    expect(row("CRITICAL")).toHaveAttribute("data-level", "CRITICAL");
    expect(screen.getByText("UNKNOWN")).toHaveClass("text-muted-foreground");
    expect(screen.getByText("DEBUG")).toHaveClass("text-muted-foreground");
    expect(screen.getByText("trace")).toHaveClass("text-muted-foreground");
    expect(screen.getByText("WARN")).toHaveClass("text-status-warning");
    expect(screen.getByText("ERROR")).toHaveClass("text-status-critical");
    expect(screen.getByText("broken")).toHaveClass("text-status-critical");
    expect(row("ERROR")).not.toHaveClass("bg-status-critical/10");
    expect(screen.getByText("INFO")).toHaveClass("text-muted-foreground");
    expect(screen.getByText("fine")).not.toHaveClass("text-muted-foreground");
    // The device links to its drone's page.
    expect(within(row("INFO")).getByRole("link", { name: "drn-0001" })).toHaveAttribute("href", "/drones/drn-0001");
  });

  test("narrow rows are taller, with the message wrapping under the rest", async () => {
    const buffer = new LogBuffer<LogEntry>();
    buffer.push(line("a long message"));
    render(<LogTail buffer={buffer} rowHeight={LOG_ROW_HEIGHT_NARROW} narrow />);
    expect(rows()[0]).toHaveStyle({ height: `${LOG_ROW_HEIGHT_NARROW}px` });
    expect(screen.getByRole("button", { name: "a long message" })).toHaveClass("basis-full");
  });

  test("50,000 lines: the DOM never holds more than about 60 rows, the buffer never more than 5,000", async () => {
    const buffer = new LogBuffer<LogEntry>();
    render(<LogTail buffer={buffer} />);
    let maxRows = 0;
    for (let chunk = 0; chunk < 100; chunk++) {
      for (let i = 0; i < 500; i++) buffer.push(line(`line ${chunk * 500 + i}`));
      expect(buffer.size).toBeLessThanOrEqual(5000);
      await frame();
      maxRows = Math.max(maxRows, rows().length);
    }
    expect(buffer.size).toBe(5000);
    expect(maxRows).toBeGreaterThan(20); // 600 px of 24 px rows
    expect(maxRows).toBeLessThanOrEqual(60);
    // Following the tail: the newest line is on screen, the oldest kept is not.
    expect(screen.getByText("line 49999")).toBeInTheDocument();
    expect(screen.queryByText("line 45000")).not.toBeInTheDocument();
    expect(rows().at(-1)).toHaveAttribute("aria-posinset", "5000");
    // About 2 s alone; make check runs it beside the Go and C suites, which
    // can more than double that. The bounds it checks do not depend on time.
  }, 20_000);

  test("renders per frame, not per line, and not at all while nothing changed", async () => {
    const buffer = new LogBuffer<LogEntry>();
    let renders = 0;
    render(
      <Profiler id="tail" onRender={() => renders++}>
        <LogTail buffer={buffer} />
      </Profiler>,
    );
    // Let the virtualiser's own updates after a scroll (its "is scrolling"
    // flag resets after 150 ms) finish before counting.
    const settle = () => act(() => new Promise<void>((resolve) => setTimeout(resolve, 200)));
    for (let i = 0; i < 100; i++) buffer.push(line(`start ${i}`)); // more than fit, so each frame scrolls
    await frame();
    await settle();
    /** Renders for lines arriving in one frame: the frame's own, plus the virtualiser's for the follow scroll. */
    const rendersFor = async (lines: number) => {
      const before = renders;
      for (let i = 0; i < lines; i++) buffer.push(line(`l${i}`));
      await frame();
      await settle();
      return renders - before;
    };
    // The tail renders once for the frame; the rest are the virtualiser's
    // own updates for the scroll, which a long jump makes a few more of.
    expect(await rendersFor(1)).toBeGreaterThanOrEqual(1);
    expect(await rendersFor(1000)).toBeLessThanOrEqual(6); // a handful, not a thousand
    await settle();
    const idle = renders;
    await frame();
    await frame();
    await frame();
    expect(renders).toBe(idle);
  });

  test("scrolled to the very top, it stays at the top as the line there drops out", async () => {
    const buffer = new LogBuffer<LogEntry>(100);
    render(<LogTail buffer={buffer} />);
    for (let i = 0; i < 100; i++) buffer.push(line(`line ${i}`));
    await frame();
    act(() => {
      scroller().scrollTop = 10; // line 0 at the top, 10 px in
    });
    await act(async () => {});
    buffer.push(line("line 100")); // line 0 drops out
    await frame();
    expect(scroller().scrollTop).toBe(0);
    expect(screen.getByText("line 1")).toBeInTheDocument();
  });

  test("a filter keeps only the lines it accepts, and dividers; scrolled up, the line on top stays", async () => {
    const buffer = new LogBuffer<LogItem>(100);
    const odd = (l: LogEntry) => l.flow_id % 2 === 1;
    render(<LogTail buffer={buffer} match={odd} />);
    for (let i = 0; i < 99; i++) buffer.push(line(`line ${i}`)); // flow_id is the line's ID
    buffer.push({ id: nextId++, skipped: 7 });
    await frame();
    const kept = buffer.toArray().filter((i) => !isLine(i) || odd(i));
    expect(rows()[0]).toHaveAttribute("aria-setsize", String(kept.length));
    expect(screen.getByRole("separator", { name: "7 lines skipped" })).toBeInTheDocument();
    for (const r of rows()) {
      const l = kept.find((i) => isLine(i) && r.textContent?.endsWith(i.message));
      if (!r.querySelector('[role="separator"]')) expect(l).toBeDefined();
    }

    act(() => {
      scroller().scrollTop = 5 * LOG_ROW_HEIGHT; // the sixth kept line on top
    });
    await act(async () => {});
    const top = kept[5] as LogEntry;
    for (let i = 0; i < 4; i++) buffer.push(line(`more ${i}`)); // the 4 oldest drop out
    await frame();
    const now = buffer.toArray().filter((i) => !isLine(i) || odd(i));
    const index = now.findIndex((i) => i.id === top.id);
    expect(index).toBeLessThan(5);
    expect(scroller().scrollTop).toBe(index * LOG_ROW_HEIGHT);
  });

  test("a render between a clear and the next frame (the virtualiser's, on a scroll) does not break", async () => {
    const buffer = new LogBuffer<LogItem>();
    render(<LogTail buffer={buffer} />);
    for (let i = 0; i < 100; i++) buffer.push(line(`line ${i}`));
    await frame();
    buffer.clear();
    act(() => {
      scroller().scrollTop = 0; // the virtualiser re-renders the tail at once
    });
    await act(async () => {});
    await frame();
    expect(screen.getByText("Waiting for log lines…")).toBeInTheDocument();
  });

  test("Jump to latest through its handle does nothing harmful while empty", async () => {
    const tail = createRef<LogTailHandle>();
    render(<LogTail buffer={new LogBuffer<LogItem>()} ref={tail} />);
    act(() => tail.current?.jumpToLatest());
    expect(screen.getByText("Waiting for log lines…")).toBeInTheDocument();
  });

  test("scrolled up with the ring full, the lines on screen stay put as old lines drop out", async () => {
    const buffer = new LogBuffer<LogEntry>(100);
    render(<LogTail buffer={buffer} />);
    for (let i = 0; i < 100; i++) buffer.push(line(`line ${i}`));
    await frame();
    act(() => {
      scroller().scrollTop = 30 * LOG_ROW_HEIGHT; // line 30 at the top
    });
    await act(async () => {}); // the scroll event
    for (let i = 100; i < 110; i++) buffer.push(line(`line ${i}`));
    await frame();
    expect(scroller().scrollTop).toBe(20 * LOG_ROW_HEIGHT); // line 30 is now index 20
    expect(buffer.at(20)?.message).toBe("line 30");
    expect(screen.getByText("line 30")).toBeInTheDocument();
  });

  test("does not follow while a row has focus, so the focused row stays; jumpToLatest follows again", async () => {
    const buffer = new LogBuffer<LogEntry>();
    const tail = createRef<LogTailHandle>();
    const away = vi.fn();
    render(<LogTail buffer={buffer} ref={tail} onScrollAway={away} />);
    for (let i = 0; i < 100; i++) buffer.push(line(`line ${i}`));
    await frame();
    const bottom = scroller().scrollTop;
    const button = screen.getByRole("button", { name: /line 99/ });
    act(() => button.focus());
    for (let i = 100; i < 150; i++) buffer.push(line(`line ${i}`));
    await frame();
    expect(scroller().scrollTop).toBe(bottom);
    expect(button).toHaveFocus();
    expect(away).not.toHaveBeenCalled(); // the user did not scroll

    act(() => tail.current?.jumpToLatest());
    buffer.push(line("line 150"));
    await frame();
    expect(screen.getByText("line 150")).toBeInTheDocument();
  });

  test("selecting a line stops following and tells its owner, as scrolling up does; jumpToLatest follows again, taking focus off the row", async () => {
    const buffer = new LogBuffer<LogEntry>();
    const tail = createRef<LogTailHandle>();
    const away = vi.fn();
    const user = userEvent.setup();
    render(<LogTail buffer={buffer} ref={tail} onScrollAway={away} />);
    for (let i = 0; i < 100; i++) buffer.push(line(`line ${i}`));
    await frame();
    const bottom = scroller().scrollTop;
    const button = screen.getByRole("button", { name: /line 99/ });
    await user.click(button);
    expect(screen.getByRole("complementary", { name: "Log line" })).toBeInTheDocument();
    expect(away).toHaveBeenCalledOnce();
    for (let i = 100; i < 150; i++) buffer.push(line(`line ${i}`));
    await frame();
    expect(scroller().scrollTop).toBe(bottom); // holds still
    await user.click(button); // hiding the details again is not a second scroll away
    expect(away).toHaveBeenCalledOnce();

    act(() => tail.current?.jumpToLatest());
    expect(scroller()).toHaveFocus();
    buffer.push(line("line 150"));
    await frame();
    expect(screen.getByText("line 150")).toBeInTheDocument();
  });

  test("stops following while scrolled up, telling its owner once, and follows again back at the bottom", async () => {
    const buffer = new LogBuffer<LogEntry>();
    const away = vi.fn();
    render(<LogTail buffer={buffer} onScrollAway={away} />);
    for (let i = 0; i < 200; i++) buffer.push(line(`line ${i}`));
    await frame();
    expect(screen.getByText("line 199")).toBeInTheDocument();
    expect(away).not.toHaveBeenCalled(); // following the tail is not scrolling away

    act(() => {
      scroller().scrollTop = 0;
    });
    await act(async () => {});
    expect(away).toHaveBeenCalledOnce();
    buffer.push(line("line 200"));
    await frame();
    expect(screen.getByText("line 0")).toBeInTheDocument();
    expect(screen.queryByText("line 200")).not.toBeInTheDocument();
    act(() => {
      scroller().scrollTop = 2 * LOG_ROW_HEIGHT; // still away: no second call
    });
    await act(async () => {});
    expect(away).toHaveBeenCalledOnce();

    act(() => {
      scroller().scrollTop = 1e9;
    });
    buffer.push(line("line 201"));
    await frame();
    expect(screen.getByText("line 201")).toBeInTheDocument();
  });

  test("a click on a row shows every field beside the list; a second click or Close hides it", async () => {
    const user = userEvent.setup();
    const buffer = new LogBuffer<LogEntry>();
    buffer.push(line("dma timeout", { level: "ERROR", error_code: 17, flow_id: 4242, firmware_ver: "1.4.2", location: { lat: 52.370216, lon: 4.895168 } }));
    buffer.push(line("plain"));
    render(<LogTail buffer={buffer} />);

    const [first, second] = rows().map((r) => within(r).getByRole("button"));
    const grid = screen.getByRole("region").parentElement as HTMLElement;
    expect(grid).not.toHaveClass("lg:grid-cols-[minmax(0,1fr)_20rem]"); // no empty column
    await user.click(first);
    expect(first).toHaveAttribute("aria-pressed", "true");
    expect(grid).toHaveClass("lg:grid-cols-[minmax(0,1fr)_20rem]");
    const panel = screen.getByRole("complementary", { name: "Log line" });
    expect(within(panel).getByRole("heading", { name: "Log line" })).toHaveFocus();
    expect(within(panel).getByText("No")).toBeInTheDocument(); // not late
    for (const text of ["2026-12-08T12:00:01.250Z", "drn-0001", "b1", "kernel", "ERROR", "17", "4242", "1.4.2", "52.37022, 4.89517", "dma timeout"]) {
      expect(within(panel).getAllByText(text).length).toBeGreaterThan(0);
    }
    await user.click(first);
    expect(screen.queryByRole("complementary")).not.toBeInTheDocument();

    await user.click(second);
    const other = screen.getByRole("complementary", { name: "Log line" });
    expect(within(other).getAllByText("—")).toHaveLength(2); // no firmware, no location
    await user.click(within(other).getByRole("button", { name: "Close details" }));
    expect(screen.queryByRole("complementary")).not.toBeInTheDocument();
    expect(second).toHaveAttribute("aria-pressed", "false");
    expect(scroller()).toHaveFocus(); // back to the list, not lost
  });

  test("Escape closes the details; other keys do not", async () => {
    const user = userEvent.setup();
    const buffer = new LogBuffer<LogEntry>();
    buffer.push(line("late one", { late: true }));
    render(<LogTail buffer={buffer} />);
    await user.click(within(rows()[0]).getByRole("button"));
    const panel = screen.getByRole("complementary");
    expect(within(panel).getByText(/^Yes/)).toBeInTheDocument();
    await user.keyboard("a");
    expect(screen.getByRole("complementary")).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("complementary")).not.toBeInTheDocument();
    expect(scroller()).toHaveFocus();
  });

  test("keeps the details of a line that has left the buffer", async () => {
    const user = userEvent.setup();
    const buffer = new LogBuffer<LogEntry>(2);
    buffer.push(line("first"));
    render(<LogTail buffer={buffer} />);
    await user.click(within(rows()[0]).getByRole("button"));
    buffer.push(line("second"));
    buffer.push(line("third"));
    await frame();
    expect(screen.queryByRole("button", { name: /first/ })).not.toBeInTheDocument();
    expect(within(screen.getByRole("complementary")).getByText("first")).toBeInTheDocument();
  });

  test("stops its frame loop when unmounted", async () => {
    const buffer = new LogBuffer<LogEntry>();
    const { unmount } = render(<LogTail buffer={buffer} />);
    unmount();
    buffer.push(line("after"));
    await frame(); // would warn about an update on an unmounted component
    expect(screen.queryByText("after")).not.toBeInTheDocument();
  });

  test("has no accessibility violations, with the details open", async () => {
    const user = userEvent.setup();
    const buffer = new LogBuffer<LogEntry>();
    buffer.push(line("boot ok"));
    const { container } = render(<LogTail buffer={buffer} />);
    await user.click(within(rows()[0]).getByRole("button"));
    expect(await axe(container)).toHaveNoViolations();
  });
});

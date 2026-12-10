import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { axe } from "vitest-axe";

import type { DroneState } from "@/lib/api";
import { API_URL } from "@/lib/config";
import { alert } from "@/test/fixtures";
import { testDrones } from "@/test/msw/handlers";
import { server as msw } from "@/test/msw/server";
import { router } from "@/test/navigation";
import { renderWithShell } from "@/test/renderWithShell";
import { setViewportWidth } from "@/test/viewport";

import { MENU_DRONES, menuItems } from "./CommandMenu";

const drones: DroneState[] = [
  ...testDrones,
  { kind: "drone", drone_id: "drn-0042", status: "ONLINE", battery_pct: 63.2, motor_temp_c: 58.1, open_alerts: 1, worst_severity: "CRITICAL", last_seen_at: "2026-12-09T10:00:29Z", version: "v" },
];

const trigger = () => screen.getByRole("button", { name: /^Search drones…/ });
const box = () => screen.getByRole("combobox", { name: "Search drones" });
const results = () => screen.getByRole("listbox", { name: "Results" });
const options = () => within(results()).getAllByRole("option");
const selected = () => options().find((o) => o.getAttribute("aria-selected") === "true");

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"], now: new Date("2026-12-09T10:00:30Z") });
  msw.use(
    http.get(`${API_URL}/api/drones`, () => HttpResponse.json({ drones, next_cursor: null })),
    http.get(`${API_URL}/api/alerts`, () => HttpResponse.json({ alerts: [alert("a1", { drone_id: "drn-0042" })], next_cursor: null })),
  );
});
afterEach(() => vi.useRealTimers());

describe("CommandMenu", () => {
  test("the header trigger opens the dialog, which lists drones as the ID is typed, with presence and alert or status", async () => {
    const user = userEvent.setup();
    renderWithShell(null); // the shell's top bar holds the menu
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    await user.click(trigger());
    const dialog = await screen.findByRole("dialog", { name: "Search drones" });
    expect(box()).toHaveFocus();
    await waitFor(() => expect(options()).toHaveLength(4)); // every drone, worst alerts first
    expect(options()[0]).toHaveTextContent("drn-0042Overheat, criticalOpen details ↵");
    expect(options()[0].querySelector("[data-status]")).toHaveAttribute("data-status", "ONLINE");
    expect(options()[1]).toHaveTextContent("drn-000182% · 41.5 °C");
    expect(options()[2]).toHaveTextContent("drn-0002Offline · 1 h"); // hmm: last seen 09:00
    expect(options()[3]).toHaveTextContent("drn-0003Unknown · never");
    expect(within(dialog).getByText("↑↓")).toBeInTheDocument(); // the key hints

    await user.type(box(), "004");
    await waitFor(() => expect(options().map((o) => o.textContent)).toEqual(["drn-0042Overheat, criticalOpen details ↵", "⌕Show logs for “004”", "⌕Filter table to IDs containing “004”"]));
    expect(within(results()).getByRole("group", { name: "Drones" })).toBeInTheDocument();
    expect(within(results()).getByRole("group", { name: "Actions" })).toBeInTheDocument();
    expect(await axe(document.body)).toHaveNoViolations();
  });

  test("the arrows move the choice, Enter opens it, Escape closes", async () => {
    const user = userEvent.setup();
    renderWithShell(null); // the shell's top bar holds the menu
    await user.click(trigger());
    await waitFor(() => expect(options()).toHaveLength(4));
    expect(box()).toHaveAttribute("aria-activedescendant", selected()!.id);
    await user.keyboard("{ArrowDown}");
    expect(selected()).toHaveTextContent(/^drn-0001/);
    await user.keyboard("{ArrowUp}{ArrowUp}"); // wraps to the end
    expect(selected()).toHaveTextContent(/^drn-0003/);
    await user.keyboard("{Enter}");
    expect(router.push).toHaveBeenCalledExactlyOnceWith("/drones/drn-0003");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());

    await user.click(trigger());
    await screen.findByRole("dialog");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(router.push).toHaveBeenCalledOnce();
  });

  test("⌘K and Ctrl+K open and close it; ⌘Enter opens the drone in a new tab", async () => {
    const user = userEvent.setup();
    const opened = vi.spyOn(window, "open").mockImplementation(() => null);
    renderWithShell(null); // the shell's top bar holds the menu
    await user.keyboard("{Meta>}k{/Meta}");
    await screen.findByRole("dialog");
    await user.keyboard("{Meta>}k{/Meta}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await user.keyboard("{Control>}k{/Control}");
    await screen.findByRole("dialog");
    await waitFor(() => expect(options().length).toBeGreaterThan(0));
    await user.keyboard("{Meta>}{Enter}{/Meta}");
    expect(opened).toHaveBeenCalledWith("/drones/drn-0042", "_blank", "noopener");
    expect(router.push).not.toHaveBeenCalled();
  });

  test("a well-formed ID no drone matches can still be opened (the not-found page answers); the actions take the query to the dashboard", async () => {
    const user = userEvent.setup();
    renderWithShell(null); // the shell's top bar holds the menu
    await user.click(trigger());
    await waitFor(() => expect(options()).toHaveLength(4));
    await user.type(box(), "no-such-drone");
    await waitFor(() => expect(options().map((o) => o.textContent)).toEqual(["Open “no-such-drone”Open details ↵", "⌕Show logs for “no-such-drone”", "⌕Filter table to IDs containing “no-such-drone”"]));
    await user.keyboard("{Enter}");
    expect(router.push).toHaveBeenLastCalledWith("/drones/no-such-drone");

    await user.click(trigger());
    await user.type(box(), "drn 1"); // not a drone ID: nothing to open
    await waitFor(() => expect(options().map((o) => o.textContent)).toEqual(["⌕Show logs for “drn 1”Go ↵", "⌕Filter table to IDs containing “drn 1”"]));
    await user.click(options()[1]);
    expect(router.push).toHaveBeenLastCalledWith("/?q=drn%201");
    await user.click(trigger());
    await user.type(box(), "drn-00{ArrowDown}{ArrowDown}{ArrowDown}{ArrowDown}{Enter}"); // past the three drones: the first action
    expect(router.push).toHaveBeenLastCalledWith("/?device=drn-00");
  });

  test("says while the drones load, and when none match; hovering an item chooses it", async () => {
    let release!: () => void;
    msw.use(http.get(`${API_URL}/api/drones`, async () => {
      await new Promise<void>((r) => (release = r));
      return HttpResponse.json({ drones, next_cursor: null });
    }));
    const user = userEvent.setup();
    renderWithShell(null); // the shell's top bar holds the menu
    await user.click(trigger());
    expect(await screen.findByText("Loading drones…")).toBeInTheDocument();
    await user.type(box(), "drn-0099"); // a drone ID can be opened before the list is here
    expect(options()[0]).toHaveTextContent("Open “drn-0099”");
    release();
    await waitFor(() => expect(screen.queryByText("Loading drones…")).not.toBeInTheDocument());
    await user.clear(box());
    await user.type(box(), "zzz!");
    await waitFor(() => expect(screen.getByText("No drones match")).toBeInTheDocument());
    await user.clear(box());
    await waitFor(() => expect(options()).toHaveLength(4));
    await user.hover(options()[2]);
    expect(selected()).toBe(options()[2]);
  });

  test("on a phone the trigger is an icon button and the dialog fills the screen", async () => {
    setViewportWidth(390);
    const user = userEvent.setup();
    renderWithShell(null); // the shell's top bar holds the menu
    expect(trigger()).toHaveClass("hidden");
    const icon = screen.getByRole("button", { name: "Search drones" });
    expect(icon).toHaveClass("size-11");
    await user.click(icon);
    expect(await screen.findByRole("dialog")).toHaveClass("h-full");
  });

  test("menuItems lists at most eight drones, the list's order, and the extras", () => {
    const many = Array.from({ length: 20 }, (_, i) => ({ ...testDrones[0], drone_id: `drn-01${String(i).padStart(2, "0")}` }));
    expect(menuItems("", many)).toHaveLength(MENU_DRONES);
    expect(menuItems("", undefined)).toEqual([]);
    expect(menuItems("drn-01", many).map((i) => i.id)).toEqual([...Array.from({ length: 8 }, (_, i) => `drone:drn-01${String(i).padStart(2, "0")}`), "logs", "table"]); // matches: no "Open"
    expect(menuItems("drn-0199", many).map((i) => i.id)).toEqual(["open:drn-0199", "logs", "table"]); // no match, a drone ID: offered anyway
    expect(menuItems("drn 1", many).map((i) => i.id)).toEqual(["logs", "table"]); // not a drone ID
  });
});

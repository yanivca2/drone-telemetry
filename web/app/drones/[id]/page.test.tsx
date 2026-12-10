import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { afterEach, expect, test, vi } from "vitest";
import { axe } from "vitest-axe";

import { API_URL } from "@/lib/config";
import { testDrones } from "@/test/msw/handlers";
import { server as msw } from "@/test/msw/server";
import { renderWithShell } from "@/test/renderWithShell";

import { ErrorBoundary } from "@/components/common/ErrorBoundary";

import DroneNotFound from "./not-found";
import DronePage, { generateMetadata } from "./page";

afterEach(() => vi.restoreAllMocks());

async function renderPage(id: string) {
  // The page suspends on its params, so React must finish rendering inside an awaited act.
  return act(async () => renderWithShell(<DronePage params={Promise.resolve({ id })} searchParams={Promise.resolve({})} />));
}

test("the drone page names the drone, shows its header, cards, alerts and command panel, and links back to the fleet", async () => {
  const { live } = await renderPage("drn-0001");

  expect(await screen.findByRole("heading", { level: 1, name: "drn-0001" })).toHaveClass("font-mono");
  expect(await screen.findByText(/^Online/)).toBeInTheDocument();
  expect(await screen.findByText("No commands sent yet")).toBeInTheDocument();
  expect(screen.getByRole("link", { name: "← Back to fleet" })).toHaveAttribute("href", "/");
  expect(screen.getByRole("button", { name: "Return to base" })).toBeInTheDocument();
  // The drone's state, frames and commands, on the one socket, filtered to
  // it; alerts unfiltered, as the alert feed shares them.
  await waitFor(() =>
    expect((live.received as { stream: string; filter?: unknown }[]).map((m) => [m.stream, m.filter]).sort()).toEqual([
      ["alerts", undefined],
      ["commands", { drone_id: "drn-0001" }],
      ["fleet", { drone_id: "drn-0001" }],
      ["logs", { drone_id: "drn-0001", severity: ["INFO", "WARN", "ERROR", "CRITICAL"] }],
      ["telemetry", { drone_id: "drn-0001" }],
    ]),
  );
  expect(await axe(document.body)).toHaveNoViolations();
});

/** Renders the page under a boundary standing in for Next's not-found one. */
async function renderCaught(id: string) {
  vi.spyOn(console, "error").mockImplementation(() => {});
  return act(async () =>
    renderWithShell(
      <ErrorBoundary fallback={<DroneNotFound />}>
        <DronePage params={Promise.resolve({ id })} searchParams={Promise.resolve({})} />
      </ErrorBoundary>,
    ),
  );
}

test("a drone the server does not know gets the not-found page", async () => {
  await renderCaught("drn-0999");
  expect(await screen.findByRole("heading", { level: 1, name: "Drone not found" })).toBeInTheDocument();
  expect(console.error).toHaveBeenCalledWith("A view failed to render:", expect.objectContaining({ message: "NEXT_NOT_FOUND" }), expect.anything());
  expect(screen.getByRole("link", { name: "Back to the fleet" })).toHaveAttribute("href", "/");
  expect(await axe(document.body)).toHaveNoViolations();
});

test("a malformed ID gets the not-found page without asking the server", async () => {
  let asked = false;
  msw.use(http.get(`${API_URL}/api/drones/:id`, () => ((asked = true), HttpResponse.json({}))));
  await renderCaught("not a drone!");
  expect(await screen.findByRole("heading", { level: 1, name: "Drone not found" })).toBeInTheDocument();
  expect(asked).toBe(false);
});

test("a drone that fails to load says so, with Retry", async () => {
  let fail = true;
  msw.use(
    http.get(`${API_URL}/api/drones/drn-0001`, () =>
      fail
        ? HttpResponse.json({ type: "x", title: "Unavailable", status: 503, detail: "the server is busy" }, { status: 503 })
        : HttpResponse.json({ drone: testDrones[0], firmware_ver: "1.0.0", latest: null, alerts: [] }),
    ),
  );
  await renderPage("drn-0001");
  const alert = await screen.findByText(/Could not load the drone: the server is busy/, {}, { timeout: 10_000 });
  fail = false;
  await userEvent.click(within(alert).getByRole("button", { name: "Retry" }));
  expect(await screen.findByText(/^Online/)).toBeInTheDocument();
}, 15_000);

test("the tab names the drone, or says it is not found for a malformed ID", async () => {
  const title = async (id: string) => (await generateMetadata({ params: Promise.resolve({ id }) } as PageProps<"/drones/[id]">)).title;
  expect(await title("drn-0007")).toBe("drn-0007");
  expect(await title("not a drone")).toBe("Drone not found");
});

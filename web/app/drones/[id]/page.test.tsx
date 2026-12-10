import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { expect, test } from "vitest";
import { axe } from "vitest-axe";

import { API_URL } from "@/lib/config";
import { testDrones } from "@/test/msw/handlers";
import { server as msw } from "@/test/msw/server";
import { renderWithShell } from "@/test/renderWithShell";

import DronePage from "./page";

async function renderPage(id: string) {
  // The page suspends on its params, so React must finish rendering inside an awaited act.
  return act(async () => renderWithShell(<DronePage params={Promise.resolve({ id })} searchParams={Promise.resolve({})} />));
}

test("the drone page names the drone, shows its header, cards, alerts and command panel, and links back to the fleet", async () => {
  const { live } = await renderPage("drn-0001");

  expect(await screen.findByRole("heading", { level: 1, name: "drn-0001" })).toBeInTheDocument();
  expect(await screen.findByText("Online")).toBeInTheDocument();
  expect(await screen.findByText("No commands sent yet")).toBeInTheDocument();
  expect(screen.getByRole("link", { name: "Back to the fleet" })).toHaveAttribute("href", "/");
  // The drone's state, frames and commands, on the one socket, filtered to
  // it; alerts unfiltered, as the alert feed shares them.
  await waitFor(() =>
    expect((live.received as { stream: string; filter?: unknown }[]).map((m) => [m.stream, m.filter]).sort()).toEqual([
      ["alerts", undefined],
      ["commands", { drone_id: "drn-0001" }],
      ["fleet", { drone_id: "drn-0001" }],
      ["telemetry", { drone_id: "drn-0001" }],
    ]),
  );
  expect(await axe(document.body)).toHaveNoViolations();
});

test("an unknown drone gets a not-found message", async () => {
  await renderPage("drn-0999");
  expect(await screen.findByRole("alert")).toHaveTextContent("No drone drn-0999 has reported.");
  expect(screen.getByRole("link", { name: "Back to the fleet" })).toHaveAttribute("href", "/");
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
  expect(await screen.findByText("Online")).toBeInTheDocument();
}, 15_000);

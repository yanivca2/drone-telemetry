import { screen, waitFor } from "@testing-library/react";
import { expect, test } from "vitest";
import { axe } from "vitest-axe";

import { renderWithShell } from "@/test/renderWithShell";

import Home from "./page";

test("home page renders the Fleet Dashboard heading on the app's live socket", async () => {
  const { live } = renderWithShell(<Home />);

  expect(screen.getByRole("heading", { level: 1, name: "Fleet Dashboard" })).toBeInTheDocument();
  await screen.findByText("Live");
  expect(live.connections).toBe(1);
  // One connection carries the page's streams: the fleet, its alerts and its logs.
  await waitFor(() => expect((live.received as { stream: string }[]).map((m) => m.stream).sort()).toEqual(["alerts", "fleet", "logs"]));
});

test("home page has no accessibility violations", async () => {
  renderWithShell(<Home />);
  await screen.findByText("Live");

  expect(await axe(document.body)).toHaveNoViolations();
});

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
  await waitFor(() => expect(live.received).toHaveLength(2)); // the v0 feed's logs and telemetry
});

test("home page has no accessibility violations", async () => {
  renderWithShell(<Home />);
  await screen.findByText("Live");

  expect(await axe(document.body)).toHaveNoViolations();
});

import { screen } from "@testing-library/react";
import { expect, test } from "vitest";
import { axe } from "vitest-axe";

import { liveSocketUrl } from "@/lib/config";
import { installFakeLiveServer } from "@/test/fakeLiveServer";
import { renderWithShell } from "@/test/renderWithShell";

import Home from "./page";

test("home page renders the Fleet Dashboard heading and connects to the live socket", async () => {
  const { server } = installFakeLiveServer(liveSocketUrl());
  renderWithShell(<Home />);

  expect(screen.getByRole("heading", { level: 1, name: "Fleet Dashboard" })).toBeInTheDocument();
  await screen.findByText("Live");
  expect(server.connections).toBe(1);
});

test("home page has no accessibility violations", async () => {
  installFakeLiveServer(liveSocketUrl());
  renderWithShell(<Home />);
  await screen.findByText("Live");

  expect(await axe(document.body)).toHaveNoViolations();
});

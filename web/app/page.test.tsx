import { render, screen } from "@testing-library/react";
import { expect, test } from "vitest";
import { axe } from "vitest-axe";

import { liveSocketUrl } from "@/lib/config";
import { installFakeLiveServer } from "@/test/fakeLiveServer";

import Home from "./page";

test("home page renders the Drone Fleet heading and connects to the live socket", async () => {
  const { server } = installFakeLiveServer(liveSocketUrl());
  render(<Home />);

  expect(screen.getByRole("heading", { level: 1, name: "Drone Fleet" })).toBeInTheDocument();
  await screen.findByText("Live");
  expect(server.connections).toBe(1);
});

test("home page has no accessibility violations", async () => {
  installFakeLiveServer(liveSocketUrl());
  const { container } = render(<Home />);
  await screen.findByText("Live");

  expect(await axe(container)).toHaveNoViolations();
});

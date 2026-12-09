import { act, render, screen } from "@testing-library/react";
import { expect, test } from "vitest";
import { axe } from "vitest-axe";

import DronePage from "./page";

test("drone placeholder names the drone and links back to the fleet", async () => {
  // The page suspends on its params, so React must finish rendering inside an awaited act.
  const { container } = await act(async () =>
    render(<DronePage params={Promise.resolve({ id: "drn-0042" })} searchParams={Promise.resolve({})} />),
  );

  expect(await screen.findByRole("heading", { level: 1, name: "drn-0042" })).toBeInTheDocument();
  expect(screen.getByRole("link", { name: "Back to the fleet" })).toHaveAttribute("href", "/");
  expect(await axe(container)).toHaveNoViolations();
});

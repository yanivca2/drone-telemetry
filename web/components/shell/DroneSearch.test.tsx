import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, test } from "vitest";
import { axe } from "vitest-axe";

import { router } from "@/test/navigation";

import { DroneSearch } from "./DroneSearch";

function setup() {
  const user = userEvent.setup();
  render(<DroneSearch />);
  return { user, input: screen.getByRole("searchbox", { name: "Drone ID" }) };
}

describe("DroneSearch", () => {
  test("opens the drone's Inspector, trimming spaces", async () => {
    const { user, input } = setup();
    await user.type(input, "  drn-0042 {Enter}");

    expect(router.push).toHaveBeenCalledExactlyOnceWith("/drones/drn-0042");
    expect(input).not.toHaveAttribute("aria-invalid");
  });

  test("does nothing for an empty search", async () => {
    const { user, input } = setup();
    await user.type(input, "   {Enter}");

    expect(router.push).not.toHaveBeenCalled();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  test("flags text that is not a drone ID until it is edited", async () => {
    const { user, input } = setup();
    await user.type(input, "drn 42{Enter}");

    expect(router.push).not.toHaveBeenCalled();
    const error = screen.getByRole("alert");
    expect(error).toHaveTextContent("Not a drone ID");
    expect(input).toHaveAttribute("aria-invalid", "true");
    expect(input).toHaveAccessibleDescription("Not a drone ID");
    expect(await axe(document.body)).toHaveNoViolations();

    await user.type(input, "{Backspace}");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(input).not.toHaveAttribute("aria-invalid");
  });

  test("is a search landmark reachable by keyboard", async () => {
    const { user, input } = setup();
    expect(screen.getByRole("search", { name: "Drone" })).toContainElement(input);
    await user.tab();
    expect(input).toHaveFocus();
  });
});

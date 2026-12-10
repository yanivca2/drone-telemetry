import { QueryClient } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { toast } from "sonner";
import { afterEach, describe, expect, test, vi } from "vitest";
import { axe } from "vitest-axe";

import { Providers } from "@/components/shell/Providers";
import type { Command, CommandRequest } from "@/lib/api";
import { API_URL, liveSocketUrl } from "@/lib/config";
import { installFakeLiveServer } from "@/test/fakeLiveServer";
import { command } from "@/test/fixtures";
import { server as msw } from "@/test/msw/server";

import { useCommands } from "@/lib/useCommands";

import { CommandPanel, currentIntervalMs, describe as describeCommand, parseInterval } from "./CommandPanel";

const t = (s: number) => `2026-12-09T10:00:${String(s).padStart(2, "0")}Z`;

type Sent = { key: string | null; body: CommandRequest };

/**
 * Serves the drone's commands (list) and answers each POST with answer, or
 * by default with a Pending command for it. Records what was sent.
 */
function serve(list: () => Command[], answer?: (sent: Sent, n: number) => Promise<Response> | Response) {
  const sent: Sent[] = [];
  const counts = { lists: 0 };
  msw.use(
    http.get(`${API_URL}/api/drones/drn-0001/commands`, ({ request }) => {
      counts.lists++;
      expect(new URL(request.url).searchParams.get("limit")).toBe("20");
      return HttpResponse.json({ commands: list() });
    }),
    http.post(`${API_URL}/api/drones/drn-0001/commands`, async ({ request }) => {
      const s = { key: request.headers.get("Idempotency-Key"), body: (await request.json()) as CommandRequest };
      sent.push(s);
      if (answer) return answer(s, sent.length);
      return HttpResponse.json(command(`c${sent.length}`, { ...s.body, params: s.body.params ?? {}, idempotency_key: s.key }), { status: 202 });
    }),
  );
  return { sent, counts };
}

/** The page's share of the panel: one useCommands, feeding the Return to base button and the card. */
function Page({ status }: { status: "ONLINE" | "OFFLINE" }) {
  const commands = useCommands("drn-0001");
  return (
    <>
      <button type="button" onClick={() => commands.send({ type: "RETURN_TO_BASE" })}>
        Return to base
      </button>
      <CommandPanel droneId="drn-0001" status={status} commands={commands} />
    </>
  );
}

async function renderPanel(status: "ONLINE" | "OFFLINE" = "ONLINE") {
  const { server } = installFakeLiveServer(liveSocketUrl());
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  const view = render(
    <Providers client={client}>
      <Page status={status} />
    </Providers>,
  );
  await waitFor(() => expect(server.received).toEqual([{ type: "subscribe", sub: "s1", stream: "commands", filter: { drone_id: "drn-0001" } }]));
  let seq = 0;
  const send = (data: Command) => server.send({ type: "event", sub: "s1", stream: "commands", seq: ++seq, data: { ...data, kind: "command" } });
  const resync = () => server.send({ type: "resync", sub: "s1", stream: "commands", seq: ++seq });
  return { ...view, send, resync, client };
}

const rows = () => within(screen.getByRole("list", { name: "Commands" })).getAllByRole("listitem");
const rowTexts = () => rows().map((r) => r.textContent);

/** A deferred answer the test releases. */
function gate() {
  let open!: (r: Response) => void;
  const promise = new Promise<Response>((resolve) => (open = resolve));
  return { promise, open };
}

// Toasts live in sonner's module state: clear them between tests.
afterEach(() => {
  vi.restoreAllMocks();
  toast.dismiss();
});

describe("CommandPanel", () => {
  test("lists the drone's last commands, newest first, each in its state", async () => {
    vi.spyOn(Date, "now").mockReturnValue(Date.parse(t(4)));
    serve(() => [
      command("c1", { created_at: t(0), status: "TIMED_OUT", finished_at: t(30) }),
      command("c2", { created_at: t(1), status: "FAILED", detail: "already charging at base", finished_at: t(2) }),
      command("c3", { created_at: t(2), status: "COMPLETED", delivered_at: t(2), finished_at: "2026-12-09T10:00:03.500Z" }),
      command("c4", { created_at: t(3), status: "DELIVERED", delivered_at: "2026-12-09T10:00:03Z", type: "SET_REPORTING_INTERVAL", params: { interval_ms: 2500 } }),
      command("c5", { created_at: t(0), status: "PENDING" }),
    ]);
    const { container } = await renderPanel();
    await screen.findByRole("list", { name: "Commands" });
    expect(rows().map((r) => r.getAttribute("data-status"))).toEqual(["DELIVERED", "COMPLETED", "FAILED", "PENDING", "TIMED_OUT"]);
    expect(rowTexts()).toEqual([
      expect.stringMatching(/^Set reporting interval to 2.5 sDelivered\s*received 10:00:03$/), // UTC, as the chart and the log rows
      "Return to baseCompletedin 1.5 s",
      "Return to baseFailedalready charging at base",
      "Return to basePendingwaiting 4 s",
      "Return to baseTimed outNo final answer from the drone within 30 s",
    ]);
    expect(screen.getByRole("heading", { name: "History" })).toBeInTheDocument();
    expect(screen.queryByRole("note")).toBeNull(); // online: no warning
    // No interval change has completed: the helper names none.
    expect(screen.getByText("How often the drone sends telemetry.")).toBeInTheDocument();
    expect(await axe(container)).toHaveNoViolations();
  });

  test("a click shows Sending at once, then follows the server to Completed; older copies never move it back", async () => {
    const answer = gate();
    const { sent } = serve(() => [], () => answer.promise);
    const { send } = await renderPanel();
    await screen.findByText("No commands sent yet");

    await userEvent.click(screen.getByRole("button", { name: "Return to base" }));
    expect(rowTexts()).toEqual(["Return to baseSending…"]);
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0].body).toEqual({ type: "RETURN_TO_BASE" });
    expect(sent[0].key).toMatch(/^[0-9a-f-]{36}$/);
    expect(screen.queryByText("Command sent")).not.toBeInTheDocument(); // not before the server takes it

    answer.open(HttpResponse.json(command("c1", { idempotency_key: sent[0].key }), { status: 202 }));
    await waitFor(() => expect(rows()[0]).toHaveAttribute("data-status", "PENDING"));
    expect(rows()).toHaveLength(1);
    expect(await screen.findByText("Command sent")).toBeInTheDocument(); // the toast
    expect(screen.getByText("Return to base · drn-0001")).toBeInTheDocument();

    act(() => send(command("c1", { status: "DELIVERED", delivered_at: t(1) })));
    await waitFor(() => expect(rows()[0]).toHaveAttribute("data-status", "DELIVERED"));
    act(() => send(command("c1", { status: "COMPLETED", delivered_at: t(1), finished_at: t(2) })));
    await waitFor(() => expect(rows()[0]).toHaveAttribute("data-status", "COMPLETED"));
    // A late or repeated copy is not further along: ignored.
    act(() => send(command("c1", { status: "PENDING" })));
    act(() => send(command("c1", { status: "DELIVERED", delivered_at: t(1) })));
    await new Promise((r) => setTimeout(r, 20));
    expect(rows()[0]).toHaveAttribute("data-status", "COMPLETED");
  });

  test("a stream event that beats the POST's answer is the same row, matched by its Idempotency-Key", async () => {
    const answer = gate();
    const { sent } = serve(() => [], () => answer.promise);
    const { send } = await renderPanel();
    await screen.findByText("No commands sent yet");
    await userEvent.click(screen.getByRole("button", { name: "Return to base" }));
    await waitFor(() => expect(sent).toHaveLength(1));

    act(() => send(command("c1", { idempotency_key: sent[0].key })));
    await waitFor(() => expect(rows()[0]).toHaveAttribute("data-status", "PENDING"));
    expect(rows()).toHaveLength(1);
    answer.open(HttpResponse.json(command("c1", { idempotency_key: sent[0].key }), { status: 202 }));
    await new Promise((r) => setTimeout(r, 20));
    expect(rows()).toHaveLength(1);
  });

  test("a failed send shows Not sent; Retry reuses the Idempotency-Key", async () => {
    const { sent } = serve(
      () => [],
      (s, n) =>
        n === 1
          ? HttpResponse.json({ type: "urn:drone-telemetry:problem:unavailable", title: "Command not sent", status: 503, detail: "the database did not answer; try again" }, { status: 503 })
          : HttpResponse.json(command("c1", { idempotency_key: s.key }), { status: 202 }),
    );
    await renderPanel();
    await screen.findByText("No commands sent yet");
    await userEvent.click(screen.getByRole("button", { name: "Return to base" }));
    await screen.findByText(/Not sent: the database did not answer; try again/);
    expect(rows()[0]).toHaveAttribute("data-state", "not-sent");
    expect(await screen.findByText("Command not sent")).toBeInTheDocument(); // the toast
    expect(screen.getByText("Return to base · drn-0001: the database did not answer; try again")).toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: "Retry Return to base" }));
    await waitFor(() => expect(rows()[0]).toHaveAttribute("data-status", "PENDING"));
    expect(sent).toHaveLength(2);
    expect(sent[1].key).toBe(sent[0].key);
    expect(rows()).toHaveLength(1);
  });

  test("each row fails and retries on its own", async () => {
    const never = new Promise<Response>(() => {});
    const { sent } = serve(
      () => [],
      (s, n) => (s.body.type === "SET_REPORTING_INTERVAL" ? never : n === 2 ? HttpResponse.error() : HttpResponse.json(command("c1", { idempotency_key: s.key }), { status: 202 })),
    );
    await renderPanel();
    await screen.findByText("No commands sent yet");
    await userEvent.click(screen.getByRole("button", { name: "Set interval" })); // stays Sending
    await waitFor(() => expect(sent).toHaveLength(1));
    await userEvent.click(screen.getByRole("button", { name: "Return to base" })); // fails beside it
    await screen.findByText(/Not sent/);
    expect(rows().map((r) => r.getAttribute("data-state"))).toEqual(["not-sent", "sending"]);
    await userEvent.click(screen.getByRole("button", { name: "Retry Return to base" }));
    await waitFor(() => expect(rows().map((r) => r.getAttribute("data-state") ?? r.getAttribute("data-status"))).toEqual(["sending", "PENDING"]));
    expect(sent.map((x) => x.body.type)).toEqual(["SET_REPORTING_INTERVAL", "RETURN_TO_BASE", "RETURN_TO_BASE"]);
  });

  test("a send that fails without a problem still says why", async () => {
    serve(() => [], () => HttpResponse.error());
    await renderPanel();
    await screen.findByText("No commands sent yet");
    await userEvent.click(screen.getByRole("button", { name: "Return to base" }));
    await screen.findByText(/Not sent: /);
  });

  test("a double click within 500 ms sends once; a click after that sends again", async () => {
    let now = Date.parse(t(0));
    vi.spyOn(Date, "now").mockImplementation(() => now);
    const { sent } = serve(() => []);
    await renderPanel();
    await screen.findByText("No commands sent yet");
    const button = screen.getByRole("button", { name: "Return to base" });
    fireEvent.click(button);
    now += 499;
    fireEvent.click(button);
    await waitFor(() => expect(rows()).toHaveLength(1));
    now += 1;
    fireEvent.click(button);
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[0].key).not.toBe(sent[1].key);
    // Another command within the window is not a double click.
    fireEvent.click(screen.getByRole("button", { name: "Set interval" }));
    await waitFor(() => expect(sent).toHaveLength(3));
  });

  test("Set Reporting Interval takes seconds, checked inline as the server would", async () => {
    const { sent } = serve(() => []);
    await renderPanel();
    await screen.findByText("No commands sent yet");
    const field = screen.getByLabelText("Reporting interval");
    expect(screen.getByText("seconds")).toBeInTheDocument(); // the unit beside the field
    const submit = screen.getByRole("button", { name: "Set interval" });
    expect(screen.queryByText(/Enter 0.2 to 60 seconds/)).toBeNull(); // untouched

    for (const bad of ["0.1", "61", "", "soon"]) {
      await userEvent.clear(field);
      if (bad) await userEvent.type(field, bad);
      expect(screen.getByText("Enter 0.2 to 60 seconds")).toBeInTheDocument();
      expect(field).toHaveAttribute("aria-invalid", "true");
      expect(submit).toBeDisabled();
    }
    await userEvent.clear(field);
    await userEvent.type(field, "2.5{Enter}");
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0].body).toEqual({ type: "SET_REPORTING_INTERVAL", params: { interval_ms: 2500 } });
    expect(field).toHaveAttribute("aria-invalid", "false");
    await waitFor(() => expect(rowTexts()[0]).toMatch(/^Set reporting interval to 2.5 sPending/));
  });

  test("an invalid interval submitted with Enter sends nothing", async () => {
    const { sent } = serve(() => []);
    await renderPanel();
    await screen.findByText("No commands sent yet");
    const field = screen.getByLabelText("Reporting interval");
    await userEvent.clear(field);
    await userEvent.type(field, "99{Enter}");
    // The disabled button blocks Enter; a form submitted anyway sends nothing either.
    fireEvent.submit(field.closest("form")!);
    await new Promise((r) => setTimeout(r, 20));
    expect(sent).toHaveLength(0);
  });

  test("an Offline drone gets a warning; sending is still allowed", async () => {
    const { sent } = serve(() => []);
    await renderPanel("OFFLINE");
    expect(await screen.findByRole("note")).toHaveTextContent("drn-0001 is offline: commands will probably time out.");
    await userEvent.click(screen.getByRole("button", { name: "Return to base" }));
    await waitFor(() => expect(sent).toHaveLength(1));
  });

  test("events before the first snapshot wait for it; a resync reloads it, keeping what is further along", async () => {
    let list: Command[] = [command("c1")];
    const answer = gate();
    let first = true;
    msw.use(
      http.get(`${API_URL}/api/drones/drn-0001/commands`, async () => {
        if (first) {
          first = false;
          return answer.promise;
        }
        return HttpResponse.json({ commands: list });
      }),
    );
    const { send, resync } = await renderPanel();
    act(() => send(command("c1", { status: "DELIVERED", delivered_at: t(1) }))); // before the snapshot
    answer.open(HttpResponse.json({ commands: [command("c1")] }));
    await waitFor(() => expect(rows()[0]).toHaveAttribute("data-status", "DELIVERED"));

    list = [command("c2", { created_at: t(5) }), command("c1")]; // c1's Pending copy is older than what we hold
    act(() => resync());
    await waitFor(() => expect(rows()).toHaveLength(2));
    expect(rows().map((r) => r.getAttribute("data-status"))).toEqual(["PENDING", "DELIVERED"]);
  });

  test("a list that fails to load offers a retry", async () => {
    let fail = true;
    msw.use(
      http.get(`${API_URL}/api/drones/drn-0001/commands`, () =>
        fail ? HttpResponse.json({ type: "x", title: "Unavailable", status: 503 }, { status: 503 }) : HttpResponse.json({ commands: [] }),
      ),
    );
    await renderPanel();
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load the commands");
    fail = false;
    await userEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("No commands sent yet")).toBeInTheDocument();
  });

  test("rows without the optional details still read sensibly; two sent together sort by ID", async () => {
    serve(() => [
      command("c1", { created_at: t(0), status: "FAILED", finished_at: t(1) }), // no reason given
      command("c2", { created_at: t(0), status: "COMPLETED", finished_at: t(25) }),
      command("c3", { created_at: t(0), status: "COMPLETED" }), // no finish time
      command("c4", { created_at: t(0), status: "DELIVERED" }), // no receipt time
    ]);
    await renderPanel();
    await screen.findByRole("list", { name: "Commands" });
    expect(rowTexts()).toEqual([
      "Return to baseDeliveredreceived ",
      "Return to baseCompletedin 0.0 s",
      "Return to baseCompletedin 25 s",
      "Return to baseFailedno reason given",
    ]);
  });

  test.each([true, false])("an answer after the panel has gone changes nothing (accepted: %s)", async (ok) => {
    const answer = gate();
    const { sent } = serve(() => [], () => answer.promise);
    const { unmount } = await renderPanel();
    await screen.findByText("No commands sent yet");
    await userEvent.click(screen.getByRole("button", { name: "Return to base" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    unmount();
    answer.open(ok ? HttpResponse.json(command("c1"), { status: 202 }) : HttpResponse.json({ type: "x", title: "No", status: 503 }, { status: 503 }));
    await new Promise((r) => setTimeout(r, 20));
  });

  test("a click before the list has loaded shows its row at once, and the command once taken", async () => {
    const list = gate();
    const answer = gate();
    const { sent } = serve(() => [], () => answer.promise);
    msw.use(http.get(`${API_URL}/api/drones/drn-0001/commands`, () => list.promise)); // the list keeps loading
    await renderPanel();
    expect(screen.getByLabelText("Loading commands")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Return to base" }));
    expect(rowTexts()).toEqual(["Return to baseSending…"]);
    await waitFor(() => expect(sent).toHaveLength(1));
    answer.open(HttpResponse.json(command("c1", { idempotency_key: sent[0].key }), { status: 202 }));
    await waitFor(() => expect(rows()[0]).toHaveAttribute("data-status", "PENDING")); // taken, list still loading
    expect(screen.getByLabelText("Loading commands")).toBeInTheDocument();

    list.open(HttpResponse.json({ commands: [command("c0", { created_at: "2026-12-09T09:59:00Z" })] }));
    await waitFor(() => expect(rows()).toHaveLength(2));
    expect(rows().map((r) => r.getAttribute("data-status"))).toEqual(["PENDING", "PENDING"]);
    expect(sent).toHaveLength(1);
  });

  test("a click while the list failed to load still shows Not sent with Retry", async () => {
    msw.use(http.get(`${API_URL}/api/drones/drn-0001/commands`, () => HttpResponse.json({ type: "x", title: "Unavailable", status: 503 }, { status: 503 })));
    msw.use(http.post(`${API_URL}/api/drones/drn-0001/commands`, () => HttpResponse.error()));
    await renderPanel();
    await screen.findByText(/Could not load the commands/);
    await userEvent.click(screen.getByRole("button", { name: "Return to base" }));
    expect(await screen.findByText(/Not sent/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Retry Return to base" })).toBeInTheDocument();
  });

  test("a refusal no retry can change shows no Retry", async () => {
    serve(
      () => [],
      () => HttpResponse.json({ type: "urn:drone-telemetry:problem:drone-not-found", title: "Drone not found", status: 404, detail: 'no drone "drn-0001" has reported' }, { status: 404 }),
    );
    await renderPanel();
    await screen.findByText("No commands sent yet");
    await userEvent.click(screen.getByRole("button", { name: "Return to base" }));
    expect(await screen.findByText(/Not sent: no drone "drn-0001" has reported/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Retry/ })).toBeNull();
  });

  test("a listed command the dashboard cannot show is left out, not a broken page", async () => {
    serve(() => [command("c1"), { ...command("c2"), status: "PAUSED" } as unknown as Command]);
    await renderPanel();
    await screen.findByRole("list", { name: "Commands" });
    expect(rows()).toHaveLength(1);
  });

  test("the Pending timer counts from this tab's click, not the server's clock", async () => {
    let now = Date.parse(t(0));
    vi.spyOn(Date, "now").mockImplementation(() => now);
    serve(() => [], (s) => HttpResponse.json(command("c1", { created_at: "2026-12-09T10:00:07Z", idempotency_key: s.key }), { status: 202 }));
    await renderPanel();
    await screen.findByText("No commands sent yet");
    fireEvent.click(screen.getByRole("button", { name: "Return to base" }));
    now += 3000; // the server's clock is 7 s ahead: its created_at must not count
    await waitFor(() => expect(rowTexts()[0]).toBe("Return to basePendingwaiting 3 s"));
  });

  test("a Timed Out command shows a late result, as it comes", async () => {
    serve(() => [command("c1", { status: "TIMED_OUT", finished_at: t(30) })]);
    const { send } = await renderPanel();
    await screen.findByRole("list", { name: "Commands" });
    expect(rowTexts()).toEqual(["Return to baseTimed outNo final answer from the drone within 30 s"]);
    act(() => send(command("c1", { status: "TIMED_OUT", finished_at: t(30), late_result: { state: "completed", received_at: "2026-12-09T10:00:30.400Z" } })));
    await waitFor(() =>
      expect(rowTexts()).toEqual(["Return to baseTimed outNo final answer from the drone within 30 s; drone reported completed 0.4 s after the deadline"]),
    );
    act(() => send(command("c1", { status: "TIMED_OUT", finished_at: t(30) }))); // an older copy: no going back
    act(() => send(command("c1", { status: "TIMED_OUT", finished_at: t(30), late_result: { state: "received", received_at: "2026-12-09T10:00:30.1Z" } }))); // older
    await new Promise((r) => setTimeout(r, 20));
    expect(rowTexts()[0]).toMatch(/drone reported completed 0.4 s after the deadline$/);
    // A later late report the server kept in its place replaces it, its time written another way.
    act(() => send(command("c1", { status: "TIMED_OUT", finished_at: t(30), late_result: { state: "failed", detail: "expired", received_at: "2026-12-09T10:00:45.000000+00:00" } })));
    await waitFor(() => expect(rowTexts()[0]).toMatch(/drone reported failed 15 s after the deadline \(expired\)$/));
  });

  test("a late result without its time still says what came", async () => {
    serve(() => [command("c1", { status: "TIMED_OUT", finished_at: t(30), late_result: { state: "completed", received_at: "0001-01-01T00:00:00Z" } })]);
    await renderPanel();
    await screen.findByRole("list", { name: "Commands" });
    expect(rowTexts()[0]).toMatch(/drone reported completed after the deadline$/);
  });

  test("a late failure shows its reason", async () => {
    serve(() => [command("c1", { status: "TIMED_OUT", finished_at: t(30), late_result: { state: "failed", detail: "expired", received_at: t(42) } })]);
    await renderPanel();
    await screen.findByRole("list", { name: "Commands" });
    expect(rowTexts()[0]).toMatch(/drone reported failed 12 s after the deadline \(expired\)$/);
  });

  test("the helper says the current interval once a change of it has completed", async () => {
    serve(() => [
      command("c1", { created_at: t(2), type: "SET_REPORTING_INTERVAL", params: { interval_ms: 2500 }, status: "PENDING" }), // not yet
      command("c2", { created_at: t(1), type: "SET_REPORTING_INTERVAL", params: { interval_ms: 1000 }, status: "COMPLETED", finished_at: t(2) }),
      command("c3", { created_at: t(0), type: "SET_REPORTING_INTERVAL", params: { interval_ms: 500 }, status: "COMPLETED", finished_at: t(1) }), // older
    ]);
    await renderPanel();
    await screen.findByRole("list", { name: "Commands" });
    expect(screen.getByText("How often the drone sends telemetry. Current: 1 s.")).toBeInTheDocument();
    expect(currentIntervalMs(undefined)).toBeUndefined();
    expect(currentIntervalMs([command("c9", { status: "COMPLETED" })])).toBeUndefined(); // a Return to base says nothing about it
  });

  test("the empty history explains itself", async () => {
    serve(() => []);
    await renderPanel();
    expect(await screen.findByText("No commands sent yet")).toBeInTheDocument();
    expect(screen.getByText("Return to base and interval changes show up here with their status.")).toBeInTheDocument();
  });

  test("shows at most the 20 newest commands", async () => {
    serve(() => Array.from({ length: 25 }, (_, i) => command(`c${String(i).padStart(2, "0")}`, { created_at: t(i) })));
    await renderPanel();
    await screen.findByRole("list", { name: "Commands" });
    expect(rows()).toHaveLength(20);
  });
});

describe("helpers", () => {
  test("parseInterval reads seconds into whole milliseconds", () => {
    expect(parseInterval(" 0.2 ")).toEqual({ ms: 200 });
    expect(parseInterval("60")).toEqual({ ms: 60000 });
    expect(parseInterval("1.2345")).toEqual({ ms: 1235 });
    expect(parseInterval("Infinity")).toEqual({ error: "Enter 0.2 to 60 seconds" });
  });

  test("describe names a command", () => {
    expect(describeCommand({ type: "RETURN_TO_BASE" })).toBe("Return to base");
    expect(describeCommand({ type: "SET_REPORTING_INTERVAL", params: { interval_ms: 500 } })).toBe("Set reporting interval to 0.5 s");
    expect(describeCommand({ type: "SET_REPORTING_INTERVAL" })).toBe("Set reporting interval to 0 s");
  });
});

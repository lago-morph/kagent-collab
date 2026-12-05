// ui-component: SessionInspector (Vitest + RTL + MSW): opened from a card,
// it shows the full UUID, Agent, creator, parent and depth, state, the held
// queue items from GET /ui/api/sessions/{id}/queue, the turns, and the
// kagent, trace and logs links.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { afterEach, describe, expect, it } from "vitest";
import queueSample from "../../../test/fixtures/ui-types/queue.json" with { type: "json" };
import type { Queue } from "../../src/api/types";
import { FakeEventSource } from "../fakeEventSource";
import { GRAFANA, healthOk } from "../fixtures";
import { busySnapshot, prSession, S_A, TRACE } from "../prFixtures";
import { healthHandler, KAGENT_BASE, renderApp, server, settle, snapshotHandler, useMockProxy } from "./harness";

let cleanup: (() => void) | undefined;
afterEach(() => cleanup?.());

describe("ui-component: SessionInspector", () => {
  useMockProxy();

  it("opens from a session card with the session's facts, queue, turns and links", async () => {
    let queueCalls = 0;
    server.use(
      snapshotHandler(busySnapshot()),
      healthHandler(healthOk()),
      http.get(`*/ui/api/sessions/${S_A}/queue`, () => {
        queueCalls++;
        return HttpResponse.json(queueSample as Queue);
      }),
    );
    cleanup = renderApp("/pr").unmountAll;
    await settle();
    act(() => FakeEventSource.last().open());
    fireEvent.click(await screen.findByTestId(`session-card-${S_A}`));
    const insp = await screen.findByTestId("session-inspector");
    expect(within(insp).getByTestId("inspector-uuid")).toHaveTextContent(S_A);
    expect(within(insp).getByTestId("inspector-agent")).toHaveTextContent("kagent/pr-reviewer");
    expect(within(insp).getByTestId("inspector-creator")).toHaveTextContent("webhook handler");
    expect(within(insp).getByTestId("inspector-parent")).toHaveTextContent("none · depth 0");
    expect(within(insp).getByTestId("inspector-state")).toHaveTextContent("working");
    const items = await within(insp).findAllByTestId("inspector-queue-item");
    expect(items).toHaveLength(2);
    expect(items[0]).toHaveTextContent('visualizer');
    expect(items[0]).toHaveTextContent('{"repo":"A","pr":102');
    expect(items[0]).toHaveTextContent("retrying (2)");
    expect(items[1]).toHaveTextContent("echo-b 2b3c4d5e");
    const turns = within(insp).getAllByTestId("inspector-turn");
    expect(turns).toHaveLength(2); // newest first: #102 running, #101 completed
    expect(turns[0]).toHaveTextContent("running");
    expect(turns[1]).toHaveTextContent("TASK_STATE_COMPLETED");
    expect(within(insp).getByTestId("inspector-open-kagent")).toHaveAttribute("href", `${KAGENT_BASE}/agents/${S_A}/chat`);
    expect(within(insp).getByTestId("inspector-trace-link").getAttribute("href")).toContain(
      encodeURIComponent(TRACE(1)),
    );
    const logs = within(insp).getByTestId("inspector-logs-link").getAttribute("href")!;
    expect(logs.startsWith(`${GRAFANA}/explore?left=`)).toBe(true);
    const left = JSON.parse(new URL(logs).searchParams.get("left")!) as { queries: { expr: string }[] };
    expect(left.queries[0].expr).toContain(`collab_session_id="${S_A}"`);
    // The held items reload when the queue count changes.
    const before = queueCalls;
    act(() =>
      FakeEventSource.last().emit(
        "session",
        "0123456789abcdef.21",
        prSession(S_A, "A", { state: "working", createdAt: "2026-11-30T17:04:01.000Z" }),
      ),
    );
    await waitFor(() => expect(queueCalls).toBe(before + 1));
  });

  it("opens from the cache row too, and says when the proxy does not know the session", async () => {
    server.use(
      snapshotHandler(busySnapshot()),
      healthHandler(healthOk()),
      http.get(`*/ui/api/sessions/${S_A}/queue`, () =>
        HttpResponse.json({ error: { code: "not_found", message: "unknown session" } }, { status: 404 }),
      ),
    );
    cleanup = renderApp("/pr").unmountAll;
    await settle();
    fireEvent.click(await screen.findByTestId("pr-cache-row-a"));
    const insp = await screen.findByTestId("session-inspector");
    expect(await within(insp).findByText("The proxy does not know this session.")).toBeInTheDocument();
  });
});

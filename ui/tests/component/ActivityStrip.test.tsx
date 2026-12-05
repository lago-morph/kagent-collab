// ui-component: ActivityStrip (Vitest + RTL + MSW): rows newest first with
// data-kind and data-trace-id, the All and A2A filters, pause with "n new",
// the full text from GET /ui/api/messages/{id} with the envelope line shown
// as the sender, reply rows matched by inReplyTo, failed and loop-guard rows.
import { act, fireEvent, screen, within } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import type { Edge, LiveEvent } from "../../src/api/types";
import { ActivityStrip } from "../../src/components/ActivityStrip/ActivityStrip";
import { EPOCH, healthOk } from "../fixtures";
import { busySnapshot, prSend, S_A, TRACE } from "../prFixtures";
import { renderWithStore, server, useMockProxy } from "./harness";

const render = () => renderWithStore(<ActivityStrip />, { snapshot: busySnapshot(), health: healthOk() });
const rows = () => within(screen.getByTestId("activity-list")).getAllByTestId("activity-row");
const row = (id: string) => rows().find((r) => r.getAttribute("data-message-id") === id)!;

describe("ui-component: ActivityStrip", () => {
  useMockProxy();

  it("lists every message newest first with kind, status and trace ID", () => {
    render();
    const all = rows();
    expect(all.map((r) => r.getAttribute("data-message-id"))).toEqual([
      "m-failed",
      "m-relay",
      "r201",
      "m201",
      "m103",
      "m102",
      "r101",
      "m101",
    ]);
    const m101 = row("m101");
    expect(m101).toHaveAttribute("data-kind", "send");
    expect(m101).toHaveAttribute("data-trace-id", TRACE(101));
    expect(m101).toHaveTextContent("visualizer → pr-reviewer 3f2a9c1e");
    expect(m101).toHaveTextContent("PR #101 on repo A");
    expect(within(m101).getByTestId("activity-preview")).toHaveTextContent('{"repo":"A","pr":101');
    expect(row("r101")).toHaveAttribute("data-kind", "reply");
    expect(row("r101")).toHaveTextContent("pr-reviewer 3f2a9c1e → reply to webhook handler");
    expect(row("r101")).toHaveTextContent("in reply to m101");
    expect(row("m103")).toHaveTextContent("queued, retrying (2)");
  });

  it("shows a loop-guard stop as a warning row and a failed message as a danger row", () => {
    render();
    const refused = row("m-relay");
    expect(refused).toHaveAttribute("data-status", "refused");
    expect(within(refused).getByTestId("activity-loop-guard")).toHaveTextContent("Loop guard: depth 9 > max 8, not sent");
    expect(within(refused).getByTestId("activity-loop-guard")).toHaveAttribute("data-tone", "warning");
    expect(refused).toHaveTextContent("echo-relay 8d4e2b6a → echo-relay (new session)");
    const failed = row("m-failed");
    expect(within(failed).getByTestId("activity-failed")).toHaveTextContent("not delivered");
    expect(within(failed).getByTestId("activity-failed")).toHaveAttribute("data-tone", "danger");
  });

  it("filters A2A rows", () => {
    const { store } = render();
    const channel: Edge = {
      ...prSend(S_A, "A", 150),
      id: "c1",
      kind: "channel",
      channel: { name: "kagent/platform-incidents", instanceId: "i1" },
    };
    act(() => store.dispatch({ type: "event", event: { epoch: EPOCH, seq: 21, type: "edge", data: channel } as LiveEvent }));
    expect(rows()).toHaveLength(9);
    fireEvent.click(screen.getByTestId("activity-filter-a2a"));
    expect(screen.getByTestId("activity-filter-a2a")).toHaveAttribute("aria-pressed", "true");
    expect(rows()).toHaveLength(8);
    expect(rows().every((r) => ["send", "reply"].includes(r.getAttribute("data-kind")!))).toBe(true);
    fireEvent.click(screen.getByTestId("activity-filter-all"));
    expect(rows()).toHaveLength(9);
  });

  it("pauses: rows freeze, 'n new' counts arrivals, and resuming shows them", () => {
    const { store } = render();
    fireEvent.click(screen.getByTestId("activity-pause"));
    act(() => {
      store.dispatch({ type: "event", event: { epoch: EPOCH, seq: 21, type: "edge", data: prSend(S_A, "A", 104) } as LiveEvent });
      store.dispatch({ type: "event", event: { epoch: EPOCH, seq: 22, type: "edge", data: prSend(S_A, "A", 105) } as LiveEvent });
      // An update to a row already shown still shows.
      store.dispatch({
        type: "event",
        event: { epoch: EPOCH, seq: 23, type: "edge", data: prSend(S_A, "A", 103, { status: "delivered" }) } as LiveEvent,
      });
    });
    expect(rows()).toHaveLength(8);
    expect(row("m103")).toHaveAttribute("data-status", "delivered");
    expect(screen.getByTestId("activity-new-count")).toHaveTextContent("2 new");
    fireEvent.click(screen.getByTestId("activity-new-count"));
    expect(rows()).toHaveLength(10);
    expect(rows()[0]).toHaveAttribute("data-message-id", "m105");
    expect(screen.queryByTestId("activity-new-count")).toBeNull();
  });

  it("expands a row to the full text, the envelope line shown as the sender and stripped from the text", async () => {
    const text = "Reviewed PR #101 in repo A.\n\n- nit: wrap errors";
    server.use(
      http.get("*/ui/api/messages/r101", () =>
        HttpResponse.json({
          id: "r101",
          text: `[collab] from agent=kagent/pr-reviewer session=${S_A} kind=reply message=r101 in_reply_to=m101 task=task-101\n\n${text}`,
          traceId: TRACE(101),
        }),
      ),
    );
    render();
    fireEvent.click(within(row("r101")).getAllByRole("button")[0]);
    expect(row("m101")).toHaveAttribute("data-highlighted", "true"); // the message it answers
    const detail = await within(row("r101")).findByTestId("activity-detail-text");
    expect(detail.textContent).toBe(text);
    const sender = within(row("r101")).getByTestId("activity-detail-sender");
    expect(sender).toHaveTextContent("from kagent/pr-reviewer 3f2a9c1e · reply · message r101 · in reply to m101 · task task-101");
    // A second click folds it away.
    fireEvent.click(within(row("r101")).getAllByRole("button")[0]);
    expect(within(row("r101")).queryByTestId("activity-detail")).toBeNull();
  });

  it("says when the proxy no longer keeps a message's text", async () => {
    server.use(
      http.get("*/ui/api/messages/m101", () =>
        HttpResponse.json({ error: { code: "not_found", message: "gone" } }, { status: 404 }),
      ),
    );
    render();
    fireEvent.click(within(row("m101")).getAllByRole("button")[0]);
    expect(await within(row("m101")).findByText(/no longer keeps this message's text/)).toBeInTheDocument();
  });

  it("shows the empty state", () => {
    renderWithStore(<ActivityStrip />, { snapshot: { ...busySnapshot(), edges: [] }, health: healthOk() });
    expect(screen.getByTestId("empty-activity")).toHaveTextContent("No messages yet");
  });
});

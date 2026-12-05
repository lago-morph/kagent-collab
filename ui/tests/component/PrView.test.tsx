// ui-component: PR review view (Vitest + RTL + MSW): the tab from phase 1
// (A2A), the A2A policy badge, empty states, session cards in fixed lanes
// with state, queue count, handling and queued PRs, forgotten sessions
// collapsed, and live updates from the stream.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { FakeEventSource } from "../fakeEventSource";
import { EPOCH, healthOk, phase0Snapshot } from "../fixtures";
import {
  busySnapshot,
  caches,
  ev,
  phase1Snapshot,
  prReply,
  prReview,
  prSend,
  prSession,
  prTurn,
  S_A,
  S_A2,
  S_B,
  type ScriptEvent,
} from "../prFixtures";
import { healthHandler, renderApp, server, settle, snapshotHandler, useMockProxy } from "./harness";

let cleanup: (() => void) | undefined;
afterEach(() => cleanup?.());

/** Emits events on the open stream from seq `from` on. */
function emit(from: number, events: ScriptEvent[]): number {
  let seq = from;
  act(() => {
    for (const e of events) FakeEventSource.last().emit(e.event, `${EPOCH}.${++seq}`, e.data);
  });
  return seq;
}

async function open(snapshot = phase1Snapshot(), path = "/pr") {
  server.use(snapshotHandler(snapshot), healthHandler(healthOk()));
  cleanup = renderApp(path).unmountAll;
  await settle();
  act(() => FakeEventSource.last().open());
}

describe("ui-component: PrView", () => {
  useMockProxy();

  it("shows the PR review tab and the A2A badge from phase 1, and opens /ui/ on it", async () => {
    await open(phase1Snapshot(), "/");
    expect(await screen.findByTestId("tab-pr")).toHaveTextContent("PR review");
    expect(screen.getByTestId("tab-system")).toBeInTheDocument();
    expect(screen.getByTestId("pr-view")).toBeInTheDocument();
    expect(screen.getByTestId("policy-badge-a2a")).toHaveTextContent("A2A: open");
    expect(screen.queryByTestId("policy-badge-kv")).toBeNull();
  });

  it("hides the tab in phase 0 and sends /pr to the System view", async () => {
    await open(phase0Snapshot(), "/pr");
    expect(await screen.findByTestId("system-view")).toBeInTheDocument();
    expect(screen.queryByTestId("tab-pr")).toBeNull();
  });

  it("shows the empty states before any session", async () => {
    await open();
    expect(await screen.findByTestId("empty-sessions")).toHaveTextContent(
      "No review sessions yet. Press New PR on repo A to play a webhook.",
    );
    expect(screen.getByTestId("pr-cache-row-a")).toHaveTextContent(/^\(none yet\)$/);
    expect(screen.getByTestId("pr-cache-row-b")).toHaveTextContent(/^\(none yet\)$/);
    expect(screen.getByTestId("empty-reviews")).toHaveTextContent("Reviews appear here.");
    expect(screen.getByTestId("empty-activity")).toBeInTheDocument();
    expect(screen.getByTestId("agent-group-pr-reviewer")).toBeInTheDocument();
  });

  it("draws the sessions in lanes with state, queue, handling, queued PRs and creator", async () => {
    await open(busySnapshot());
    const a = await screen.findByTestId(`session-card-${S_A}`);
    expect(a).toHaveAttribute("data-state", "working");
    expect(within(a).getByTestId("session-state")).toHaveTextContent("working");
    expect(within(a).getByTestId("session-queue-count")).toHaveTextContent("q 1");
    expect(within(a).getByTestId("session-queue-count")).toHaveAttribute("data-tone", "info");
    expect(within(a).getByTestId("session-retrying")).toBeInTheDocument();
    expect(within(a).getByTestId("session-handling")).toHaveTextContent("handling: PR #102");
    expect(within(a).getByTestId("session-queued")).toHaveTextContent("queued: #103");
    expect(within(a).getByTestId("session-creator")).toHaveTextContent("by webhook handler");
    const b = screen.getByTestId(`session-card-${S_B}`);
    expect(within(b).getByTestId("session-queue-count")).toHaveAttribute("data-tone", "muted");
    expect(within(b).getByTestId("session-handling")).toHaveTextContent("handling: none");
    // Fixed lanes: A above B, by createdAt.
    const group = screen.getByTestId("agent-group-pr-reviewer");
    const ids = within(group)
      .getAllByTestId(/^session-card-/)
      .map((el) => el.getAttribute("data-testid"));
    expect(ids).toEqual([`session-card-${S_A}`, `session-card-${S_B}`]);
    // Cache rows: exactly the short ID; the PR count beside it.
    expect(screen.getByTestId("pr-cache-row-a")).toHaveTextContent(/^2e3f4a5b$/);
    expect(screen.getByTestId("pr-cache-row-a").parentElement).toHaveTextContent("(3 PRs)");
  });

  it("collapses forgotten sessions under 'earlier sessions (n)', faded", async () => {
    await open(busySnapshot());
    const toggle = await screen.findByTestId("earlier-sessions-toggle");
    expect(toggle).toHaveTextContent("earlier sessions (1)");
    expect(screen.queryByTestId(`session-card-${S_A2}`)).toBeNull();
    fireEvent.click(toggle);
    expect(screen.getByTestId(`session-card-${S_A2}`)).toHaveStyle({ opacity: "0.5" });
  });

  it("follows the stream: a new session, queue count up and down, the next PR handled, a review", async () => {
    await open();
    let seq = emit(1, [
      ev("session", prSession(S_A, "A", { state: "starting" })),
      ev("edge", prSend(S_A, "A", 101)),
      ev("caches", caches(S_A, null)),
    ]);
    const card = await screen.findByTestId(`session-card-${S_A}`);
    expect(card).toHaveAttribute("data-state", "starting");
    expect(screen.getByTestId("pr-cache-row-a")).toHaveTextContent(/^2e3f4a5b$/);
    seq = emit(seq, [
      ev("edge", prSend(S_A, "A", 101, { status: "delivered" })),
      ev("session", prSession(S_A, "A", { state: "working" })),
      ev("turn", prTurn(S_A, 101, false)),
      ev("edge", prSend(S_A, "A", 102)),
      ev("session", prSession(S_A, "A", { state: "working", queueDepth: 1, retrying: true })),
      ev("edge", prSend(S_A, "A", 103)),
      ev("session", prSession(S_A, "A", { state: "working", queueDepth: 2, retrying: true })),
    ]);
    const q = within(card).getByTestId("session-queue-count");
    expect(q).toHaveTextContent("q 2");
    expect(within(card).getByTestId("session-queued")).toHaveTextContent("queued: #102, #103");
    expect(within(card).getByTestId("session-handling")).toHaveTextContent("PR #101");
    // Forget is disabled while a PR queue is non-empty.
    expect(screen.getByTestId("pr-forget-sessions")).toBeDisabled();
    seq = emit(seq, [
      ev("turn", prTurn(S_A, 101, true)),
      ev("edge", prReply(S_A, "A", 101)),
      ev("review", prReview(S_A, "A", 101)),
      ev("edge", prSend(S_A, "A", 102, { status: "delivered" })),
      ev("session", prSession(S_A, "A", { state: "working", queueDepth: 1 })),
    ]);
    expect(q).toHaveTextContent("q 1");
    expect(within(card).getByTestId("session-handling")).toHaveTextContent("PR #102");
    expect(screen.getByTestId("review-item-a-101")).toHaveTextContent("Reviewed PR #101 in repo A.");
    emit(seq, [
      ev("turn", prTurn(S_A, 102, true)),
      ev("edge", prReply(S_A, "A", 102)),
      ev("review", prReview(S_A, "A", 102)),
      ev("edge", prSend(S_A, "A", 103, { status: "delivered" })),
      ev("session", prSession(S_A, "A", { state: "working", queueDepth: 0 })),
    ]);
    expect(q).toHaveTextContent("q 0");
    await waitFor(() => expect(screen.getByTestId("pr-forget-sessions")).toBeEnabled());
  });

  it("fades the old cards after a forget, and a new session takes the lane", async () => {
    await open(busySnapshot());
    await screen.findByTestId(`session-card-${S_A}`);
    let seq = emit(20, [
      ev("session", prSession(S_A, "A", { createdAt: "2026-11-30T17:04:01.000Z" })),
      ev("caches", caches(null, null)),
    ]);
    expect(screen.getByTestId("pr-cache-row-a")).toHaveTextContent("(none yet)");
    expect(screen.getByTestId("earlier-sessions-toggle")).toHaveTextContent("earlier sessions (3)");
    expect(screen.getByTestId("empty-sessions")).toBeInTheDocument();
    seq = emit(seq, [
      ev("session", prSession("aaaaaaaa-1111-2222-3333-444444444444", "A", { state: "starting", createdAt: "2026-11-30T17:06:00.000Z" })),
      ev("caches", caches("aaaaaaaa-1111-2222-3333-444444444444", null)),
    ]);
    expect(screen.getByTestId("session-card-aaaaaaaa-1111-2222-3333-444444444444")).toBeInTheDocument();
    expect(screen.getByTestId("earlier-sessions-toggle")).toHaveTextContent("earlier sessions (3)");
  });
});

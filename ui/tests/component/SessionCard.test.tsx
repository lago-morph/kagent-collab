// ui-component: SessionCard, QueueBadge and CacheRows (Vitest + RTL) on
// their own: each state, the queue badge tones and retrying dot, the
// creator label, and the cache rows' text.
import { fireEvent, screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { CacheRows } from "../../src/components/CacheRows/CacheRows";
import { creatorLabel } from "../../src/components/labels";
import { QueueBadge } from "../../src/components/QueueBadge/QueueBadge";
import { SessionCard } from "../../src/components/SessionCard/SessionCard";
import { prWork } from "../../src/store/selectors";
import { healthOk } from "../fixtures";
import { busySnapshot, caches, phase1Snapshot, prSession, PR_AGENT, S_A, S_B } from "../prFixtures";
import { renderWithStore } from "./harness";

const opts = { snapshot: phase1Snapshot(), health: healthOk() };

describe("ui-component: QueueBadge", () => {
  it("is muted at 0, info above, with the retrying dot only while retrying", () => {
    const { rerender } = renderWithStore(<QueueBadge count={0} retrying={false} />, opts);
    const badge = screen.getByTestId("session-queue-count");
    expect(badge).toHaveTextContent("q 0");
    expect(badge).toHaveAttribute("data-tone", "muted");
    expect(screen.queryByTestId("session-retrying")).toBeNull();
    rerender(<QueueBadge count={3} retrying />);
    expect(badge).toHaveTextContent("q 3");
    expect(badge).toHaveAttribute("data-tone", "info");
    expect(badge).toHaveAttribute("data-count", "3");
    expect(screen.getByTestId("session-retrying")).toBeInTheDocument();
  });
});

describe("ui-component: SessionCard", () => {
  it.each(["starting", "working", "idle", "failed"] as const)("shows the %s state", (state) => {
    renderWithStore(<SessionCard session={prSession(S_A, "A", { state })} creator="webhook handler" />, opts);
    const card = screen.getByTestId(`session-card-${S_A}`);
    expect(card).toHaveAttribute("data-state", state);
    expect(within(card).getByTestId("session-state")).toHaveTextContent(state);
    expect(card).toHaveTextContent("3f2a9c1e");
    expect(card).toHaveTextContent(`pr-A-3f2a9c1e`);
  });

  it("names the PR it handles and the PRs queued behind it, and opens on click", () => {
    const v = busySnapshot();
    const onOpen = vi.fn();
    renderWithStore(
      <SessionCard
        session={v.sessions.find((s) => s.id === S_A)!}
        work={prWork(v.edges, v.turns, PR_AGENT).get(S_A)}
        creator="webhook handler"
        onOpen={onOpen}
      />,
      opts,
    );
    const card = screen.getByTestId(`session-card-${S_A}`);
    expect(within(card).getByTestId("session-handling")).toHaveAttribute("data-pr", "102");
    expect(within(card).getByTestId("session-queued")).toHaveAttribute("data-prs", "103");
    fireEvent.click(card);
    expect(onOpen).toHaveBeenCalledWith(S_A);
  });

  it("labels who created a session", () => {
    expect(creatorLabel(prSession(S_A, "A"), PR_AGENT)).toBe("webhook handler");
    expect(creatorLabel({ ...prSession(S_A, "A"), agent: "kagent/echo-a" }, PR_AGENT)).toBe("visualizer");
    expect(
      creatorLabel({ ...prSession(S_A, "A"), createdBy: "a2a_send", parentSessionId: S_B, depth: 1 }, PR_AGENT),
    ).toBe("a2a_send from 9c0d77e1");
    expect(creatorLabel({ ...prSession(S_A, "A"), createdBy: "channel-setup" }, PR_AGENT)).toBe("channel setup");
  });
});

describe("ui-component: CacheRows", () => {
  it("shows the short ID and PR count, or '(none yet)'", () => {
    const v = busySnapshot();
    const onOpen = vi.fn();
    renderWithStore(
      <CacheRows repos={["A", "B"]} caches={caches(S_A, null)} work={prWork(v.edges, v.turns, PR_AGENT)} onOpen={onOpen} />,
      opts,
    );
    const a = screen.getByTestId("pr-cache-row-a");
    expect(a.textContent).toBe("3f2a9c1e");
    expect(a).toHaveAttribute("data-session-id", S_A);
    expect(a.parentElement).toHaveTextContent("repo A");
    expect(a.parentElement).toHaveTextContent("(3 PRs)");
    expect(screen.getByTestId("pr-cache-row-b").textContent).toBe("(none yet)");
    fireEvent.click(a);
    expect(onOpen).toHaveBeenCalledWith(S_A);
  });
});

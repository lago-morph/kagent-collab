// unit: ui/pr-store — phase 1 (A2A): the reducer for review, caches, session
// queue fields and refused edges; the PR selectors (handling and queued PRs
// per session, reviews by repo) and their memoization; lane layout
// determinism.
import { describe, expect, it } from "vitest";
import type { Edge, LiveEvent, Session } from "../api/types";
import { EPOCH } from "../../tests/fixtures";
import {
  at,
  busySnapshot,
  caches,
  phase1Snapshot,
  prReply,
  prReview,
  prSend,
  prSession,
  prTurn,
  PR_AGENT,
  S_A,
  S_A2,
  S_B,
} from "../../tests/prFixtures";
import { initialState, reduce, type State } from "./reducer";
import {
  laneLayout,
  parsePrBody,
  prWork,
  reviewsByRepo,
  selectActivityEdges,
  selectPrLanes,
  selectPrQueuesBusy,
  selectPrWork,
  selectReviewsByRepo,
} from "./selectors";

const load = (snap = phase1Snapshot()): State => reduce(initialState, { type: "snapshot", snapshot: snap });
const apply = (s: State, ...events: Omit<LiveEvent, "epoch" | "seq">[]): State =>
  events.reduce(
    (acc, e) => reduce(acc, { type: "event", event: { epoch: EPOCH, seq: acc.view!.seq + 1, ...e } as LiveEvent }),
    s,
  );

describe("unit: ui/pr-reducer", () => {
  it("adds reviews in arrival order and upserts a repeated review by id", () => {
    let s = load();
    s = apply(s, { type: "review", data: prReview(S_A, "A", 101) }, { type: "review", data: prReview(S_A, "A", 102) });
    s = apply(s, { type: "review", data: { ...prReview(S_A, "A", 101), text: "again" } });
    expect(s.view!.reviews.map((r) => [r.pr, r.text])).toEqual([
      [101, "again"],
      [102, "Reviewed PR #102 in repo A."],
    ]);
  });

  it("replaces the caches whole, and marks the sessions a forget dropped", () => {
    let s = load();
    s = apply(s, { type: "session", data: prSession(S_A, "A", { state: "starting" }) });
    s = apply(s, { type: "caches", data: caches(S_A, null) });
    expect(s.view!.caches.repos).toEqual({ A: S_A, B: null });
    expect(s.forgotten).toEqual([]);
    s = apply(s, { type: "session", data: prSession(S_B, "B") }, { type: "caches", data: caches(S_A, S_B) });
    const before = s.forgotten;
    s = apply(s, { type: "trace", data: { traceId: "a".repeat(32), root: "x", start: at(0), error: false } });
    expect(s.forgotten).toBe(before); // untouched by other events
    s = apply(s, { type: "caches", data: caches(null, null) });
    expect(s.view!.caches.repos).toEqual({ A: null, B: null });
    expect(s.forgotten).toEqual([S_A, S_B]);
    // A new session for A is current; the old ones stay forgotten.
    s = apply(s, { type: "session", data: prSession(S_A2, "A", { createdAt: at(9) }) });
    s = apply(s, { type: "caches", data: caches(S_A2, null) });
    expect(s.forgotten).toEqual([S_A, S_B]);
  });

  it("on load, forgets the PR sessions that are neither cached nor starting", () => {
    const s = load(
      phase1Snapshot({
        sessions: [
          prSession(S_A, "A"),
          prSession(S_B, "B", { state: "starting" }),
          prSession(S_A2, "A"),
          { ...prSession("echo-1", "A"), agent: "kagent/echo-a" },
        ],
        caches: caches(S_A2, null),
      }),
    );
    expect(s.forgotten).toEqual([S_A]);
  });

  it("applies session queue fields: queueDepth up and down, retrying on and off", () => {
    let s = load();
    const states: [number, boolean][] = [
      [0, false],
      [1, false],
      [2, true],
      [1, false],
      [0, false],
    ];
    for (const [queueDepth, retrying] of states) {
      s = apply(s, { type: "session", data: prSession(S_A, "A", { state: "working", queueDepth, retrying }) });
      expect(s.view!.sessions).toHaveLength(1);
      expect(s.view!.sessions[0]).toMatchObject({ queueDepth, retrying });
    }
  });

  it("keeps a refused edge as sent: status refused with its loopGuard, never upserted to delivered", () => {
    const refused = busySnapshot().edges.find((e) => e.status === "refused")!;
    let s = load();
    s = apply(s, { type: "edge", data: refused });
    expect(s.view!.edges).toEqual([refused]);
    expect(s.view!.edges[0].loopGuard).toEqual({ limit: "max_depth", value: 9, max: 8, rootId: S_A });
    expect(s.view!.edges[0].to.session).toBeUndefined();
  });
});

describe("unit: ui/pr-selectors", () => {
  it("parses the PR body, even from a preview cut short", () => {
    expect(parsePrBody('{"repo":"A","pr":101,"title":"t","author":"a"}')).toEqual({ repo: "A", pr: 101 });
    expect(parsePrBody('{"repo":"B","pr":201,"title":"a very long ti')).toEqual({ repo: "B", pr: 201 });
    expect(parsePrBody("hello")).toBeNull();
  });

  it("finds the PR each session handles and the PRs queued behind it", () => {
    const v = busySnapshot();
    const w = prWork(v.edges, v.turns, PR_AGENT);
    expect(w.get(S_A)?.handling?.pr).toBe(102);
    expect(w.get(S_A)?.queued.map((r) => r.pr)).toEqual([103]);
    expect(w.get(S_A)?.all.map((r) => [r.pr, r.phase])).toEqual([
      [101, "done"],
      [102, "handling"],
      [103, "queued"],
    ]);
    expect(w.get(S_B)?.handling).toBeNull();
    expect(w.get(S_B)?.all.map((r) => r.pr)).toEqual([201]);
    expect(w.has("8d4e2b6a-1c3f-4a5b-8e9d-0f1a2b3c4d5e")).toBe(false); // echo traffic is not a PR
  });

  it("counts a PR as done once its turn ended, before the reply edge arrives, and when it failed", () => {
    const edges: Edge[] = [prSend(S_A, "A", 101, { status: "delivered" }), prSend(S_A, "A", 102, { status: "failed" })];
    const w = prWork(edges, [prTurn(S_A, 101, true)], PR_AGENT).get(S_A)!;
    expect(w.handling).toBeNull();
    expect(w.all.map((r) => r.phase)).toEqual(["done", "done"]);
    const w2 = prWork([...edges, prReply(S_A, "A", 102)], [], PR_AGENT).get(S_A)!;
    expect(w2.all.map((r) => r.phase)).toEqual(["handling", "done"]);
  });

  it("groups reviews by repo, oldest first", () => {
    const g = reviewsByRepo([prReview(S_A, "A", 101), prReview(S_B, "B", 201), prReview(S_A, "A", 102)]);
    expect(g.get("A")?.map((r) => r.pr)).toEqual([101, 102]);
    expect(g.get("B")?.map((r) => r.pr)).toEqual([201]);
  });

  it("memoizes: an unrelated event returns the same derived objects", () => {
    let s = load(busySnapshot());
    const lanes = selectPrLanes(s);
    const work = selectPrWork(s);
    const byRepo = selectReviewsByRepo(s);
    const rows = selectActivityEdges(s);
    s = apply(s, { type: "trace", data: { traceId: "b".repeat(32), root: "x", start: at(0), error: false } });
    expect(selectPrLanes(s)).toBe(lanes);
    expect(selectPrWork(s)).toBe(work);
    expect(selectReviewsByRepo(s)).toBe(byRepo);
    expect(selectActivityEdges(s)).toBe(rows);
    s = apply(s, { type: "review", data: prReview(S_A, "A", 102) });
    expect(selectReviewsByRepo(s)).not.toBe(byRepo);
    expect(selectPrWork(s)).toBe(work); // reviews do not feed it
  });

  it("lists activity newest first, and says when any PR queue is non-empty", () => {
    const s = load(busySnapshot());
    expect(selectActivityEdges(s)[0].id).toBe("m-failed");
    expect(selectPrQueuesBusy(s)).toBe(true);
    const idle = apply(s, { type: "session", data: prSession(S_A, "A", { createdAt: at(1) }) });
    expect(selectPrQueuesBusy(idle)).toBe(false);
  });
});

describe("unit: ui/lane-layout", () => {
  const sessions: Session[] = [
    prSession(S_B, "B", { createdAt: at(2) }),
    prSession(S_A, "A", { createdAt: at(1) }),
    prSession(S_A2, "A", { createdAt: at(-60) }),
    { ...prSession("ffffffff-0000-0000-0000-000000000000", "B", { createdAt: at(2) }) },
    { ...prSession("eeeeeeee-0000-0000-0000-000000000000", "A"), agent: "kagent/echo-a" },
  ];

  it("stacks one Agent's sessions by createdAt, then ID, and splits off the forgotten", () => {
    const l = laneLayout(sessions, PR_AGENT, [S_A2]);
    expect(l.current.map((s) => s.id)).toEqual([S_A, S_B, "ffffffff-0000-0000-0000-000000000000"]);
    expect(l.earlier.map((s) => s.id)).toEqual([S_A2]);
  });

  it("is the same whatever order the sessions arrived in", () => {
    const want = laneLayout(sessions, PR_AGENT, [S_A2]);
    for (let i = 0; i < sessions.length; i++) {
      const rotated = [...sessions.slice(i), ...sessions.slice(0, i)];
      expect(laneLayout(rotated, PR_AGENT, [S_A2])).toEqual(want);
      expect(laneLayout([...rotated].reverse(), PR_AGENT, [S_A2])).toEqual(want);
    }
  });

  it("appends a new session at the bottom without moving the others", () => {
    const before = laneLayout(sessions, PR_AGENT, []).current.map((s) => s.id);
    const after = laneLayout(
      [...sessions, prSession("aaaaaaaa-0000-0000-0000-000000000000", "A", { createdAt: at(3) })],
      PR_AGENT,
      [],
    ).current.map((s) => s.id);
    expect(after.slice(0, before.length)).toEqual(before);
    expect(after.at(-1)).toBe("aaaaaaaa-0000-0000-0000-000000000000");
  });
});

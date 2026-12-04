// unit: ui/reducer — snapshot then events, duplicates, gaps, epoch change, caps.
import { describe, expect, it } from "vitest";
import type { Edge, LiveEvent, RecentTrace, Turn } from "../api/types";
import { EPOCH, phase0Snapshot, session, traceA } from "../../tests/fixtures";
import { EDGE_CAP, initialState, reduce, TRACE_CAP, TURN_CAP, type State } from "./reducer";

const loaded = (seq = 3): State => reduce(initialState, { type: "snapshot", snapshot: phase0Snapshot({ seq }) });
const ev = (seq: number, e: Omit<LiveEvent, "epoch" | "seq">, epoch = EPOCH) =>
  ({ type: "event", event: { epoch, seq, ...e } as LiveEvent }) as const;

const edge = (id: string): Edge => ({
  id,
  kind: "send",
  from: { actor: "visualizer" },
  to: { session: "s", agent: "kagent/echo-a" },
  status: "queued",
  attempts: 0,
  preview: "hi",
  at: "2026-11-30T17:04:02.000Z",
  traceId: "",
});
const turn = (taskId: string, state = "working"): Turn => ({
  session: "s",
  taskId,
  messageId: "m",
  state,
  start: "2026-11-30T17:04:02.000Z",
  traceId: "",
});
const trace = (n: number): RecentTrace => ({ ...traceA, traceId: n.toString(16).padStart(32, "0") });

describe("unit: ui/reducer", () => {
  it("applies the snapshot, then the next events in seq order", () => {
    let s = loaded(3);
    expect(s.view?.seq).toBe(3);
    s = reduce(s, ev(4, { type: "session", data: session("new-1", "kagent/echo-b") }));
    s = reduce(s, ev(5, { type: "trace", data: trace(9) }));
    expect(s.view?.seq).toBe(5);
    expect(s.view?.sessions.map((x) => x.id)).toContain("new-1");
    expect(s.view?.recentTraces.at(-1)?.traceId).toBe(trace(9).traceId);
    expect(s.resyncNeeded).toBe(false);
  });

  it("ignores events before the first snapshot", () => {
    const s = reduce(initialState, ev(1, { type: "trace", data: trace(1) }));
    expect(s).toBe(initialState);
  });

  it("ignores duplicates and events already in the snapshot (seq <= state.seq)", () => {
    const s = loaded(3);
    expect(reduce(s, ev(3, { type: "trace", data: trace(1) }))).toBe(s);
    expect(reduce(s, ev(1, { type: "trace", data: trace(1) }))).toBe(s);
    const s4 = reduce(s, ev(4, { type: "trace", data: trace(2) }));
    expect(reduce(s4, ev(4, { type: "trace", data: trace(3) }))).toBe(s4);
  });

  it("marks a resync on a gap and applies nothing after it", () => {
    const s = reduce(loaded(3), ev(5, { type: "trace", data: trace(1) }));
    expect(s.resyncNeeded).toBe(true);
    expect(s.view?.seq).toBe(3);
    expect(reduce(s, ev(4, { type: "trace", data: trace(2) }))).toBe(s);
    // A new snapshot clears it.
    const fresh = reduce(s, { type: "snapshot", snapshot: phase0Snapshot({ seq: 9 }) });
    expect(fresh.resyncNeeded).toBe(false);
    expect(fresh.view?.seq).toBe(9);
  });

  it("marks a resync on another epoch, and a new-epoch snapshot replaces everything", () => {
    const s = reduce(loaded(3), ev(4, { type: "trace", data: trace(1) }, "feedfacecafebeef"));
    expect(s.resyncNeeded).toBe(true);
    const fresh = reduce(s, {
      type: "snapshot",
      snapshot: phase0Snapshot({ epoch: "feedfacecafebeef", seq: 1, recentTraces: [], sessions: [] }),
    });
    expect(fresh.view?.epoch).toBe("feedfacecafebeef");
    expect(fresh.view?.recentTraces).toEqual([]);
    expect(fresh.view?.sessions).toEqual([]);
  });

  it("upserts by id and keeps untouched slices by reference", () => {
    let s = loaded(0);
    const before = s.view!;
    s = reduce(s, ev(1, { type: "edge", data: edge("m1") }));
    s = reduce(s, ev(2, { type: "edge", data: { ...edge("m1"), status: "delivered" } }));
    expect(s.view?.edges).toHaveLength(1);
    expect(s.view?.edges[0].status).toBe("delivered");
    expect(s.view?.recentTraces).toBe(before.recentTraces);
    s = reduce(s, ev(3, { type: "turn", data: turn("t1") }));
    s = reduce(s, ev(4, { type: "turn", data: turn("t1", "completed") }));
    expect(s.view?.turns).toEqual([turn("t1", "completed")]);
    s = reduce(s, ev(5, { type: "trace", data: { ...traceA, error: true } }));
    expect(s.view?.recentTraces.filter((t) => t.traceId === traceA.traceId)).toEqual([{ ...traceA, error: true }]);
    s = reduce(s, ev(6, { type: "policy", data: { a2a: "enforce", kv: "open", channel: "open", object: "open" } }));
    expect(s.view?.policy.a2a).toBe("enforce");
  });

  it("caps edges and turns at 2,000 and traces at 50, dropping the oldest", () => {
    let s = loaded(0);
    let seq = 0;
    for (let i = 0; i < EDGE_CAP + 5; i++) s = reduce(s, ev(++seq, { type: "edge", data: edge(`m${i}`) }));
    for (let i = 0; i < TURN_CAP + 3; i++) s = reduce(s, ev(++seq, { type: "turn", data: turn(`t${i}`) }));
    for (let i = 0; i < TRACE_CAP + 7; i++) s = reduce(s, ev(++seq, { type: "trace", data: trace(i + 100) }));
    expect(s.view?.edges).toHaveLength(EDGE_CAP);
    expect(s.view?.edges[0].id).toBe("m5");
    expect(s.view?.edges.at(-1)?.id).toBe(`m${EDGE_CAP + 4}`);
    expect(s.view?.turns).toHaveLength(TURN_CAP);
    expect(s.view?.turns[0].taskId).toBe("t3");
    expect(s.view?.recentTraces).toHaveLength(TRACE_CAP);
    expect(s.view?.recentTraces.at(-1)?.traceId).toBe(trace(TRACE_CAP + 106).traceId);
  });
});

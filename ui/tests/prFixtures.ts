// Phase 1 (A2A) fixtures for the PR review view, shared by Vitest and
// Playwright. Shapes follow T6's Go-written samples in test/fixtures/ui-types/.
import type {
  DemoCaches,
  DemoPrResponse,
  Edge,
  EventData,
  EventType,
  Review,
  Session,
  Snapshot,
  Turn,
} from "../src/api/types";
import emptySnapshot from "../../test/fixtures/ui-types/snapshot-empty.json" with { type: "json" };
import { EPOCH } from "./fixtures";

const clone = <T>(v: T): T => JSON.parse(JSON.stringify(v)) as T;

export const PR_AGENT = "kagent/pr-reviewer";
export const S_A = "3f2a9c1e-0b7d-4e2a-9f10-6c1d2e3f4a5b";
export const S_B = "9c0d77e1-5b2a-4c3d-8e9f-1a2b3c4d5e6f";
export const S_A2 = "5b1e02aa-7c8d-4e9f-a0b1-c2d3e4f5a6b7";
export const TRACE = (n: number) => n.toString(16).padStart(32, "0");

/** 17:04:00 plus n seconds, as RFC 3339 with ms. */
export const at = (n: number) => new Date(Date.parse("2026-11-30T17:04:00.000Z") + n * 1000).toISOString();

export function prSession(id: string, repo: string, over: Partial<Session> = {}): Session {
  return {
    id,
    agent: PR_AGENT,
    name: `pr-${repo}-${id.slice(0, 8)}`,
    createdBy: "visualizer",
    depth: 0,
    rootId: id,
    state: "idle",
    queueDepth: 0,
    retrying: false,
    createdAt: at(0),
    lastTraceId: TRACE(1),
    ...over,
  };
}

export const prBody = (repo: string, pr: number) =>
  JSON.stringify({ repo, pr, title: "Fix retry jitter", author: "dana" });

/** The webhook handler's PR request: visualizer -> pr-reviewer session. */
export function prSend(session: string, repo: string, pr: number, over: Partial<Edge> = {}): Edge {
  return {
    id: `m${pr}`,
    kind: "send",
    from: { actor: "visualizer" },
    to: { session, agent: PR_AGENT },
    status: "queued",
    attempts: 0,
    preview: prBody(repo, pr),
    at: at(pr % 100),
    traceId: TRACE(pr),
    ...over,
  };
}

/** pr-reviewer's automatic reply to the PR request, back to the visualizer. */
export function prReply(session: string, repo: string, pr: number, over: Partial<Edge> = {}): Edge {
  return {
    id: `r${pr}`,
    kind: "reply",
    from: { session, agent: PR_AGENT },
    to: { actor: "visualizer" },
    inReplyTo: `m${pr}`,
    taskId: `task-${pr}`,
    status: "delivered",
    attempts: 0,
    preview: `Reviewed PR #${pr} in repo ${repo}.`,
    at: at((pr % 100) + 5),
    deliveredAt: at((pr % 100) + 5),
    traceId: TRACE(pr),
    ...over,
  };
}

export function prReview(session: string, repo: "A" | "B", pr: number): Review {
  return {
    id: `r${pr}`,
    repo,
    pr,
    sessionId: session,
    text: `Reviewed PR #${pr} in repo ${repo}.`,
    at: at((pr % 100) + 5),
    traceId: TRACE(pr),
  };
}

export function prTurn(session: string, pr: number, ended: boolean): Turn {
  return {
    session,
    taskId: `task-${pr}`,
    messageId: `m${pr}`,
    state: ended ? "TASK_STATE_COMPLETED" : "TASK_STATE_WORKING",
    start: at(pr % 100),
    end: ended ? at((pr % 100) + 5) : undefined,
    traceId: TRACE(pr),
  };
}

export const caches = (a: string | null, b: string | null): DemoCaches => ({ repos: { A: a, B: b }, responders: {} });

/** A phase 1 (A2A) snapshot: the PR scenario, nothing happened yet. */
export function phase1Snapshot(over: Partial<Snapshot> = {}): Snapshot {
  const s = clone(emptySnapshot) as Snapshot;
  return {
    ...s,
    epoch: EPOCH,
    seq: 1,
    phase: 1,
    catalog: { ...s.catalog, agents: ["kagent/echo-a", "kagent/echo-b", PR_AGENT] },
    scenarios: { ...s.scenarios, pr: { agent: PR_AGENT, repos: ["A", "B"] } },
    caches: caches(null, null),
    ...over,
  };
}

/**
 * Mid-script: repo A's session handling PR #102 with #103 queued (retrying),
 * PR #101 reviewed; repo B's session idle after PR #201; one forgotten
 * session from before; an echo chain with a loop-guard refusal and a failed
 * send.
 */
export function busySnapshot(): Snapshot {
  const old = prSession(S_A2, "A", { createdAt: at(-60), name: "pr-A-5b1e02aa" });
  return phase1Snapshot({
    seq: 20,
    sessions: [
      old,
      prSession(S_A, "A", { state: "working", queueDepth: 1, retrying: true, createdAt: at(1) }),
      prSession(S_B, "B", { createdAt: at(2) }),
    ],
    edges: [
      prSend(S_A, "A", 101, { status: "delivered" }),
      prReply(S_A, "A", 101),
      prSend(S_A, "A", 102, { status: "delivered" }),
      prSend(S_A, "A", 103, { attempts: 2 }),
      prSend(S_B, "B", 201, { status: "delivered" }),
      prReply(S_B, "B", 201),
      {
        id: "m-relay",
        kind: "send",
        from: { session: "8d4e2b6a-1c3f-4a5b-8e9d-0f1a2b3c4d5e", agent: "kagent/echo-relay" },
        to: { agent: "kagent/echo-relay" },
        status: "refused",
        loopGuard: { limit: "max_depth", value: 9, max: 8, rootId: S_A },
        attempts: 0,
        preview: '{"relay": 1}',
        at: at(30),
        traceId: TRACE(300),
      },
      {
        id: "m-failed",
        kind: "send",
        from: { session: "8d4e2b6a-1c3f-4a5b-8e9d-0f1a2b3c4d5e", agent: "kagent/echo-a" },
        to: { session: "7c9e6679-7425-40de-944b-e07fc1f90ae7", agent: "kagent/echo-b" },
        status: "failed",
        attempts: 1,
        preview: "please answer",
        at: at(31),
        traceId: TRACE(301),
      },
    ],
    turns: [prTurn(S_A, 101, true), prTurn(S_A, 102, false), prTurn(S_B, 201, true)],
    reviews: [prReview(S_A, "A", 101), prReview(S_B, "B", 201)],
    caches: caches(S_A, S_B),
  });
}

export function prResponse(over: Partial<DemoPrResponse> = {}): DemoPrResponse {
  return {
    actionId: "7c9e6679-7425-40de-944b-e07fc1f90ae7",
    traceId: TRACE(102),
    messageId: "m102",
    repo: "A",
    pr: 102,
    sessionId: S_A,
    created: false,
    queued: false,
    queuePosition: 0,
    ...over,
  };
}

/** One SSE event with its data, before an id is given. */
export type ScriptEvent = { [K in Exclude<EventType, "resync">]: { event: K; data: EventData[K] } }[Exclude<
  EventType,
  "resync"
>];
export const ev = <K extends Exclude<EventType, "resync">>(event: K, data: EventData[K]) =>
  ({ event, data }) as ScriptEvent;

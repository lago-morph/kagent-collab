// Selectors over the store. Each returns a slice by reference or a primitive,
// so useSyncExternalStore sees a stable value between unrelated events.
// Derived values are memoized on their inputs' references (createSelector).
import type { AgentRef, CheckResult, Edge, Health, MessageId, Review, Session, SessionId, Turn } from "../api/types";
import { FOOTER_CHECKS, type FooterItem } from "../api/links";
import type { State } from "./reducer";

export const selectView = (s: State) => s.view;
export const selectLoaded = (s: State) => s.view !== null;
export const selectPhase = (s: State) => s.view?.phase ?? null;
export const selectPolicy = (s: State) => s.view?.policy ?? null;
export const selectBuild = (s: State) => s.view?.build ?? null;
export const selectCatalog = (s: State) => s.view?.catalog ?? null;
export const selectSessions = (s: State) => s.view?.sessions ?? null;
export const selectRecentTraces = (s: State) => s.view?.recentTraces ?? null;
export const selectConnection = (s: State) => s.connection;
export const selectLastContactAt = (s: State) => s.lastContactAt;
export const selectHealth = (s: State) => s.health;
export const selectGrafanaBaseUrl = (s: State) => s.health?.grafanaBaseUrl ?? "";

/** A footer item's state: ok when all its checks are ok; unknown before the first poll. */
export function footerItemState(
  health: Health | null,
  item: FooterItem,
): { ok: boolean | null; detail: string } {
  if (!health) return { ok: null, detail: "" };
  const results: (CheckResult | undefined)[] = FOOTER_CHECKS[item].map((c) => health.checks[c]);
  const ok = results.every((r) => r?.ok === true);
  const detail = results
    .filter((r): r is CheckResult => !!r && !r.ok && !!r.detail)
    .map((r) => r.detail)
    .join("; ");
  return { ok, detail };
}

/** Telemetry is delayed when the collector or otel-lgtm is not ok (ui-spec §7). */
export function telemetryDelayed(health: Health | null): boolean {
  return footerItemState(health, "telemetry").ok === false;
}

/** Primitives that exist from a phase on (glossary phases, ui-spec §6). */
export const PRIMITIVE_FROM_PHASE = { a2a: 1, kv: 2, channel: 3, object: 5 } as const;

// ---------------------------------------------------------------------------
// Phase 1 (A2A): the PR review view.

/** Memoizes `combine` on the references its inputs return. */
export function createSelector<A extends unknown[], R>(
  inputs: { [K in keyof A]: (s: State) => A[K] },
  combine: (...args: A) => R,
): (s: State) => R {
  let last: { args: A; result: R } | null = null;
  return (s: State) => {
    const args = inputs.map((f) => f(s)) as A;
    if (last && args.every((a, i) => a === last!.args[i])) return last.result;
    const result = combine(...args);
    last = { args, result };
    return result;
  };
}

export const selectEdges = (s: State) => s.view?.edges ?? null;
export const selectTurns = (s: State) => s.view?.turns ?? null;
export const selectReviews = (s: State) => s.view?.reviews ?? null;
export const selectCaches = (s: State) => s.view?.caches ?? null;
export const selectForgotten = (s: State) => s.forgotten;
export const selectPrScenario = (s: State) => s.view?.scenarios.pr ?? null;
export const selectPrAgent = (s: State) => s.view?.scenarios.pr.agent ?? null;

/** One Agent's sessions in fixed lanes: the current ones, and the forgotten ones ("earlier sessions (n)"). */
export interface Lanes {
  current: Session[];
  earlier: Session[];
}

const byCreated = (a: Session, b: Session) =>
  Date.parse(a.createdAt) - Date.parse(b.createdAt) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0);

/**
 * Fixed-lane layout (ui-spec §4.1, architecture/ui.md "Graph layout"):
 * sessions stack by createdAt, then by ID so equal times never swap. A new
 * session appends at the bottom and nothing else moves. Deterministic: the
 * same sessions give the same lanes whatever order they arrived in.
 */
export function laneLayout(sessions: readonly Session[], agent: AgentRef, forgotten: readonly SessionId[]): Lanes {
  const gone = new Set(forgotten);
  const mine = sessions.filter((s) => s.agent === agent).sort(byCreated);
  return { current: mine.filter((s) => !gone.has(s.id)), earlier: mine.filter((s) => gone.has(s.id)) };
}

export const selectPrLanes = createSelector(
  [selectSessions, selectPrAgent, selectForgotten],
  (sessions, agent, forgotten): Lanes | null => (sessions && agent ? laneLayout(sessions, agent, forgotten) : null),
);

/** The PR a demo PR request carries, read from its body `{"repo","pr","title","author"}`. */
export function parsePrBody(text: string): { repo: string; pr: number } | null {
  try {
    const v: unknown = JSON.parse(text);
    if (typeof v === "object" && v !== null) {
      const o = v as Record<string, unknown>;
      if (typeof o.repo === "string" && typeof o.pr === "number") return { repo: o.repo, pr: o.pr };
    }
  } catch {
    // A preview cut at 200 characters is not JSON; read the two fields directly.
  }
  const repo = /"repo"\s*:\s*"([^"]*)"/.exec(text);
  const pr = /"pr"\s*:\s*(\d+)/.exec(text);
  return repo && pr ? { repo: repo[1], pr: Number(pr[1]) } : null;
}

/** One PR request from the webhook handler (the visualizer) to a PR session. */
export interface PrRequest {
  messageId: MessageId;
  sessionId: SessionId;
  repo: string;
  pr: number;
  /** queued: held in the proxy; handling: delivered, turn not ended; done: answered, or failed. */
  phase: "queued" | "handling" | "done";
}

/** Per session: the PR it is handling, the PRs queued behind it, and every PR it was sent. */
export interface PrWork {
  handling: PrRequest | null;
  queued: PrRequest[];
  all: PrRequest[];
}

/**
 * Which PR each session handles and which are queued behind it (ui-spec
 * §2.2). A PR request is a send edge from the visualizer to a session of
 * the PR Agent. It is done once a reply edge answers it (`inReplyTo`), its
 * turn has ended, or it failed.
 */
export function prWork(edges: readonly Edge[], turns: readonly Turn[], agent: AgentRef): Map<SessionId, PrWork> {
  const answered = new Set<MessageId>();
  for (const e of edges) if (e.kind === "reply" && e.inReplyTo) answered.add(e.inReplyTo);
  for (const t of turns) if (t.end) answered.add(t.messageId);
  const out = new Map<SessionId, PrWork>();
  for (const e of edges) {
    if (e.kind !== "send" || e.from.actor !== "visualizer" || e.to.agent !== agent || !e.to.session) continue;
    const body = parsePrBody(e.preview);
    if (!body) continue;
    const phase: PrRequest["phase"] =
      answered.has(e.id) || e.status === "failed" ? "done" : e.status === "queued" ? "queued" : "handling";
    const req: PrRequest = { messageId: e.id, sessionId: e.to.session, ...body, phase };
    let w = out.get(req.sessionId);
    if (!w) out.set(req.sessionId, (w = { handling: null, queued: [], all: [] }));
    w.all.push(req);
    if (phase === "queued") w.queued.push(req);
    else if (phase === "handling" && !w.handling) w.handling = req;
  }
  return out;
}

export const selectPrWork = createSelector(
  [selectEdges, selectTurns, selectPrAgent],
  (edges, turns, agent): Map<SessionId, PrWork> =>
    edges && turns && agent ? prWork(edges, turns, agent) : new Map<SessionId, PrWork>(),
);

/** Reviews grouped by repo, each list oldest first. */
export function reviewsByRepo(reviews: readonly Review[]): Map<string, Review[]> {
  const out = new Map<string, Review[]>();
  for (const r of reviews) out.set(r.repo, [...(out.get(r.repo) ?? []), r]);
  return out;
}

export const selectReviewsByRepo = createSelector([selectReviews], (reviews) => reviewsByRepo(reviews ?? []));

/** The activity strip holds the newest 500 rows (ui-spec §4.6). */
export const ACTIVITY_CAP = 500;

/** Activity rows, newest first. */
export const selectActivityEdges = createSelector([selectEdges], (edges): Edge[] =>
  (edges ?? []).slice(-ACTIVITY_CAP).reverse(),
);

/** True while any session of the PR Agent holds a message: "Forget sessions" is disabled then. */
export const selectPrQueuesBusy = createSelector([selectSessions, selectPrAgent], (sessions, agent) =>
  (sessions ?? []).some((s) => s.agent === agent && s.queueDepth > 0),
);

/** A session by ID, for the inspector. */
export function selectSession(id: SessionId | null) {
  return (s: State) => (id ? (s.view?.sessions.find((x) => x.id === id) ?? null) : null);
}

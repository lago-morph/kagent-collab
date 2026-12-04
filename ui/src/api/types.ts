// The /ui/api contracts (architecture/ui.md "Contracts"). The Go structs in
// internal/liveview/types.go and admin.HealthResponse are the source; the
// contract test ui/types (src/api/types.contract.test.ts) parses the samples Go
// writes into test/fixtures/ui-types/ with the guards below, so drift fails.

export type SessionId = string; // kagent session UUID = A2A contextId
export type AgentRef = string; // "namespace/name"
export type MessageId = string; // collab message_id
export type TraceId = string; // 32 hex, "" when unknown
export type Time = string; // RFC 3339 with ms

export type Primitive = "a2a" | "channel" | "kv" | "object";
export type PolicyMode = "open" | "enforce";

export interface Session {
  id: SessionId;
  agent: AgentRef;
  name: string;
  createdBy: "visualizer" | "channel-setup" | "a2a_send";
  parentSessionId?: SessionId;
  depth: number;
  rootId?: string;
  channelInstanceId?: string;
  state: "starting" | "working" | "idle" | "failed";
  queueDepth: number;
  retrying: boolean;
  createdAt: Time;
  lastTurnAt?: Time;
  lastTraceId: TraceId;
}

export interface Endpoint {
  session?: SessionId;
  agent?: AgentRef;
  actor?: "visualizer";
}

/** A loop-guard refusal on a refused edge ("Loop guard: depth 9 > max 8, not sent"). */
export interface LoopGuard {
  limit: "max_depth" | "max_fanout_per_root";
  value: number; // the hop, or the sessions created under the root, the send would reach
  max: number; // a2a.loopGuard.maxDepth or a2a.loopGuard.maxFanoutPerRoot
  rootId: SessionId;
}

export interface Edge {
  id: MessageId;
  kind: "send" | "reply" | "channel";
  from: Endpoint;
  to: Endpoint; // no session on a refused send that would have created one
  inReplyTo?: MessageId;
  taskId?: string;
  channel?: { name: AgentRef; instanceId: string };
  status: "queued" | "delivered" | "failed" | "refused"; // refused: stopped by the loop guard, never queued
  loopGuard?: LoopGuard; // refused only
  attempts: number;
  preview: string;
  at: Time;
  deliveredAt?: Time;
  traceId: TraceId;
}

export interface Turn {
  session: SessionId;
  taskId: string;
  messageId: MessageId;
  state: string;
  start: Time;
  end?: Time;
  traceId: TraceId;
}

export interface KvEntry {
  key: string;
  value: string;
  version: number;
  updatedBy: { agent: AgentRef; sessionId: SessionId } | null;
  updatedAt: Time;
  traceId: TraceId;
}

export interface KvStoreView {
  store: AgentRef;
  revision: number;
  entries: KvEntry[];
}

export interface ObjectEntry {
  sessionId: SessionId;
  agent: AgentRef;
  store: AgentRef;
  object: string;
  direction: "fetch" | "upload";
  state: "issued" | "uploaded";
  sha256?: string;
  bytes?: number;
  issuedAt: Time;
  traceId: TraceId;
}

export interface Review {
  id: MessageId;
  repo: "A" | "B";
  pr: number;
  sessionId: SessionId;
  text: string;
  at: Time;
  traceId: TraceId;
}

export interface Denial {
  id: string;
  subject: { agent: AgentRef; sessionId: SessionId };
  verb: string;
  primitive: Primitive;
  object: string;
  rule: string;
  reason: string;
  at: Time;
  traceId: TraceId;
}

export interface DemoCaches {
  repos: Record<string, SessionId | null>; // keys "A", "B"
  responders: Record<AgentRef, SessionId | null>;
}

export type Policy = Record<Primitive, PolicyMode>;

export interface Warning {
  code: string;
  message: string;
  at: Time;
}

export interface RecentTrace {
  traceId: TraceId;
  root: string;
  start: Time;
  error: boolean;
}

export interface Resync {
  reason: "epoch" | "expired" | "invalid";
}

export interface Rule {
  kind: "Agent" | "Channel" | "KVStore" | "ObjectStore";
  name: AgentRef;
  yaml: string;
}

export interface Snapshot {
  epoch: string;
  seq: number;
  phase: number;
  policy: Policy;
  catalog: {
    agents: AgentRef[];
    channels: { name: AgentRef; writer: AgentRef; listeners: AgentRef[] }[];
    kvStores: AgentRef[];
    objectStores: AgentRef[];
  };
  scenarios: {
    pr: { agent: AgentRef; repos: string[]; kvStore?: AgentRef; objectStore?: AgentRef };
    incident: {
      alerts: { id: string; label: string; responder: AgentRef }[];
      kvStore?: AgentRef;
      objectStore?: AgentRef;
    };
  };
  sessions: Session[];
  edges: Edge[];
  turns: Turn[];
  kv: KvStoreView[];
  objects: ObjectEntry[];
  reviews: Review[];
  denials: Denial[];
  caches: DemoCaches;
  warnings: Warning[];
  rules: Rule[];
  recentTraces: RecentTrace[];
  build: { proxy: string; kagent: string };
}

export type HealthCheckName = "proxy" | "controller" | "agentgateway" | "collector" | "otelLgtm";
export const HEALTH_CHECKS: readonly HealthCheckName[] = [
  "proxy",
  "controller",
  "agentgateway",
  "collector",
  "otelLgtm",
];

export interface CheckResult {
  ok: boolean;
  detail?: string;
  checkedAt: Time;
}

export interface Health {
  epoch: string;
  ok: boolean;
  grafanaBaseUrl: string;
  checks: Record<HealthCheckName, CheckResult>;
}

/** GET /ui/api/sessions/{id}/queue: the messages held for one session, head first. */
export interface QueueItem {
  messageId: MessageId;
  kind: "send" | "reply" | "channel";
  from: Endpoint;
  preview: string;
  enqueuedAt: Time;
  attempts: number; // > 0: the head, being retried
  traceId: TraceId;
}

export interface Queue {
  sessionId: SessionId;
  items: QueueItem[];
}

export interface MessageText {
  id: MessageId;
  text: string;
  traceId: TraceId;
}

export interface ErrorBody {
  error: { code: string; message: string };
}

// The demo controls (architecture/ui.md "Demo-control endpoints"), from phase 1 (A2A).

export type Repo = "A" | "B";

/** POST /ui/api/demo/pr body. */
export interface DemoPrRequest {
  repo: Repo;
}

/** POST /ui/api/demo/pr answer, 202 once the PR request is in the session's queue. */
export interface DemoPrResponse {
  actionId: string;
  traceId: TraceId; // the demo.action/pr trace, for the toast
  messageId: MessageId; // the review's in_reply_to
  repo: Repo;
  pr: number;
  sessionId: SessionId;
  created: boolean; // this click created the repo's session
  queued: boolean; // queuePosition > 0
  queuePosition: number; // 0 = sent at once; else the 1-based place in the session's queue ("queued n")
}

/** POST /ui/api/demo/forget-sessions body; "incident" does nothing until phase 3 (channels). */
export interface ForgetSessionsRequest {
  scenario: "pr" | "incident";
}

/** POST /ui/api/demo/forget-sessions answer (200). */
export interface ForgetSessionsResponse {
  caches: DemoCaches;
}

/** Every SSE event type and its data (architecture/ui.md, the events table). */
export interface EventData {
  session: Session;
  edge: Edge;
  turn: Turn;
  kv: KvStoreView;
  objects: ObjectEntry[];
  review: Review;
  denial: Denial;
  caches: DemoCaches;
  policy: Policy;
  warning: Warning;
  trace: RecentTrace;
  resync: Resync;
}
export type EventType = keyof EventData;
export const EVENT_TYPES: readonly EventType[] = [
  "session",
  "edge",
  "turn",
  "kv",
  "objects",
  "review",
  "denial",
  "caches",
  "policy",
  "warning",
  "trace",
  "resync",
];

/** One applied SSE event: the parsed id plus its typed data. */
export type LiveEvent = {
  [K in Exclude<EventType, "resync">]: { epoch: string; seq: number; type: K; data: EventData[K] };
}[Exclude<EventType, "resync">];

// ---------------------------------------------------------------------------
// Runtime guards. Strict enough to catch a renamed, retyped or missing field;
// used by the client on what the proxy sends and by the contract test.

type Guard<T> = (v: unknown) => v is T;

const isObj = (v: unknown): v is Record<string, unknown> =>
  typeof v === "object" && v !== null && !Array.isArray(v);
const isStr = (v: unknown): v is string => typeof v === "string";
const isNum = (v: unknown): v is number => typeof v === "number" && Number.isFinite(v);
const isBool = (v: unknown): v is boolean => typeof v === "boolean";
const isTime = (v: unknown): v is string => isStr(v) && !Number.isNaN(Date.parse(v));
const oneOf =
  <T extends string>(...vals: T[]) =>
  (v: unknown): v is T =>
    isStr(v) && (vals as string[]).includes(v);
const arrOf =
  <T>(g: Guard<T>) =>
  (v: unknown): v is T[] =>
    Array.isArray(v) && v.every(g);
const opt =
  <T>(g: Guard<T>) =>
  (v: unknown): v is T | undefined =>
    v === undefined || g(v);
const nullable =
  <T>(g: Guard<T>) =>
  (v: unknown): v is T | null =>
    v === null || g(v);
const recordOf =
  <T>(g: Guard<T>) =>
  (v: unknown): v is Record<string, T> =>
    isObj(v) && Object.values(v).every(g);

/** An object whose every listed field passes its guard, and nothing else. */
function shape<T>(fields: Record<string, Guard<unknown>>): Guard<T> {
  return (v: unknown): v is T => {
    if (!isObj(v)) return false;
    for (const k of Object.keys(v)) if (!(k in fields)) return false;
    return Object.entries(fields).every(([k, g]) => g(v[k]));
  };
}

export const isSession = shape<Session>({
  id: isStr,
  agent: isStr,
  name: isStr,
  createdBy: oneOf("visualizer", "channel-setup", "a2a_send"),
  parentSessionId: opt(isStr),
  depth: isNum,
  rootId: opt(isStr),
  channelInstanceId: opt(isStr),
  state: oneOf("starting", "working", "idle", "failed"),
  queueDepth: isNum,
  retrying: isBool,
  createdAt: isTime,
  lastTurnAt: opt(isTime),
  lastTraceId: isStr,
});

const isEndpoint = shape<Endpoint>({
  session: opt(isStr),
  agent: opt(isStr),
  actor: opt(oneOf("visualizer")),
});

export const isEdge = shape<Edge>({
  id: isStr,
  kind: oneOf("send", "reply", "channel"),
  from: isEndpoint,
  to: isEndpoint,
  inReplyTo: opt(isStr),
  taskId: opt(isStr),
  channel: opt(shape({ name: isStr, instanceId: isStr })),
  status: oneOf("queued", "delivered", "failed", "refused"),
  loopGuard: opt(
    shape<LoopGuard>({
      limit: oneOf("max_depth", "max_fanout_per_root"),
      value: isNum,
      max: isNum,
      rootId: isStr,
    }),
  ),
  attempts: isNum,
  preview: isStr,
  at: isTime,
  deliveredAt: opt(isTime),
  traceId: isStr,
});

export const isTurn = shape<Turn>({
  session: isStr,
  taskId: isStr,
  messageId: isStr,
  state: isStr,
  start: isTime,
  end: opt(isTime),
  traceId: isStr,
});

export const isKvStoreView = shape<KvStoreView>({
  store: isStr,
  revision: isNum,
  entries: arrOf(
    shape<KvEntry>({
      key: isStr,
      value: isStr,
      version: isNum,
      updatedBy: nullable(shape({ agent: isStr, sessionId: isStr })),
      updatedAt: isTime,
      traceId: isStr,
    }),
  ),
});

export const isObjectEntry = shape<ObjectEntry>({
  sessionId: isStr,
  agent: isStr,
  store: isStr,
  object: isStr,
  direction: oneOf("fetch", "upload"),
  state: oneOf("issued", "uploaded"),
  sha256: opt(isStr),
  bytes: opt(isNum),
  issuedAt: isTime,
  traceId: isStr,
});

export const isReview = shape<Review>({
  id: isStr,
  repo: oneOf("A", "B"),
  pr: isNum,
  sessionId: isStr,
  text: isStr,
  at: isTime,
  traceId: isStr,
});

const isPrimitive = oneOf<Primitive>("a2a", "channel", "kv", "object");

export const isDenial = shape<Denial>({
  id: isStr,
  subject: shape({ agent: isStr, sessionId: isStr }),
  verb: isStr,
  primitive: isPrimitive,
  object: isStr,
  rule: isStr,
  reason: isStr,
  at: isTime,
  traceId: isStr,
});

export const isDemoCaches = shape<DemoCaches>({
  repos: recordOf(nullable(isStr)),
  responders: recordOf(nullable(isStr)),
});

const isMode = oneOf<PolicyMode>("open", "enforce");
export const isPolicy = shape<Policy>({ a2a: isMode, channel: isMode, kv: isMode, object: isMode });

export const isWarning = shape<Warning>({ code: isStr, message: isStr, at: isTime });

export const isRecentTrace = shape<RecentTrace>({
  traceId: isStr,
  root: isStr,
  start: isTime,
  error: isBool,
});

export const isResync = shape<Resync>({ reason: oneOf("epoch", "expired", "invalid") });

export const isSnapshot = shape<Snapshot>({
  epoch: isStr,
  seq: isNum,
  phase: isNum,
  policy: isPolicy,
  catalog: shape({
    agents: arrOf(isStr),
    channels: arrOf(shape({ name: isStr, writer: isStr, listeners: arrOf(isStr) })),
    kvStores: arrOf(isStr),
    objectStores: arrOf(isStr),
  }),
  scenarios: shape({
    pr: shape({ agent: isStr, repos: arrOf(isStr), kvStore: opt(isStr), objectStore: opt(isStr) }),
    incident: shape({
      alerts: arrOf(shape({ id: isStr, label: isStr, responder: isStr })),
      kvStore: opt(isStr),
      objectStore: opt(isStr),
    }),
  }),
  sessions: arrOf(isSession),
  edges: arrOf(isEdge),
  turns: arrOf(isTurn),
  kv: arrOf(isKvStoreView),
  objects: arrOf(isObjectEntry),
  reviews: arrOf(isReview),
  denials: arrOf(isDenial),
  caches: isDemoCaches,
  warnings: arrOf(isWarning),
  rules: arrOf(
    shape<Rule>({ kind: oneOf("Agent", "Channel", "KVStore", "ObjectStore"), name: isStr, yaml: isStr }),
  ),
  recentTraces: arrOf(isRecentTrace),
  build: shape({ proxy: isStr, kagent: isStr }),
});

const isCheckResult = shape<CheckResult>({ ok: isBool, detail: opt(isStr), checkedAt: isTime });

export const isHealth: Guard<Health> = (v: unknown): v is Health =>
  shape<Health>({
    epoch: isStr,
    ok: isBool,
    grafanaBaseUrl: isStr,
    checks: recordOf(isCheckResult),
  })(v) && HEALTH_CHECKS.every((k) => k in (v as Health).checks);

export const isQueue = shape<Queue>({
  sessionId: isStr,
  items: arrOf(
    shape<QueueItem>({
      messageId: isStr,
      kind: oneOf("send", "reply", "channel"),
      from: isEndpoint,
      preview: isStr,
      enqueuedAt: isTime,
      attempts: isNum,
      traceId: isStr,
    }),
  ),
});

export const isMessageText = shape<MessageText>({ id: isStr, text: isStr, traceId: isStr });

export const isErrorBody = shape<ErrorBody>({ error: shape({ code: isStr, message: isStr }) });

export const isDemoPrResponse = shape<DemoPrResponse>({
  actionId: isStr,
  traceId: isStr,
  messageId: isStr,
  repo: oneOf<Repo>("A", "B"),
  pr: isNum,
  sessionId: isStr,
  created: isBool,
  queued: isBool,
  queuePosition: isNum,
});

export const isForgetSessionsResponse = shape<ForgetSessionsResponse>({ caches: isDemoCaches });

/** The data guard for each event type. */
export const EVENT_GUARDS: { [K in EventType]: Guard<EventData[K]> } = {
  session: isSession,
  edge: isEdge,
  turn: isTurn,
  kv: isKvStoreView,
  objects: arrOf(isObjectEntry),
  review: isReview,
  denial: isDenial,
  caches: isDemoCaches,
  policy: isPolicy,
  warning: isWarning,
  trace: isRecentTrace,
  resync: isResync,
};

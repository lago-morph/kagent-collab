// The browser's only backend is the proxy, on the same origin
// (architecture/ui.md "Shape"). No credentials are sent or stored.
import {
  EVENT_GUARDS,
  EVENT_TYPES,
  isDemoPrResponse,
  isErrorBody,
  isForgetSessionsResponse,
  isHealth,
  isMessageText,
  isQueue,
  isSnapshot,
  type DemoPrResponse,
  type EventData,
  type EventType,
  type ForgetSessionsRequest,
  type ForgetSessionsResponse,
  type Health,
  type MessageText,
  type Queue,
  type Repo,
  type SessionId,
  type Snapshot,
} from "./types";

export const API_BASE = "/ui/api";

/** Parses an SSE id `<epoch>.<seq>`; null when it is not that shape. */
export function parseEventId(id: string): { epoch: string; seq: number } | null {
  const dot = id.lastIndexOf(".");
  if (dot <= 0 || dot === id.length - 1) return null;
  const seqText = id.slice(dot + 1);
  if (!/^\d+$/.test(seqText)) return null;
  const seq = Number(seqText);
  if (!Number.isSafeInteger(seq)) return null;
  return { epoch: id.slice(0, dot), seq };
}

/**
 * A failed /ui/api call. `code` is the shared error code from the proxy's
 * `{error:{code,message}}` body; "unreachable" when no answer came back, and
 * "internal" when the answer was not that shape.
 */
export class ApiError extends Error {
  constructor(
    readonly code: string,
    message: string,
    readonly status: number,
  ) {
    super(message);
    this.name = "ApiError";
  }
}

async function call<T>(
  method: "GET" | "POST",
  path: string,
  guard: (v: unknown) => v is T,
  body?: unknown,
): Promise<T> {
  let res: Response;
  try {
    res = await fetch(API_BASE + path, {
      method,
      credentials: "same-origin",
      headers: body === undefined ? undefined : { "content-type": "application/json" },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch {
    throw new ApiError("unreachable", "proxy unreachable", 0);
  }
  let parsed: unknown;
  try {
    parsed = await res.json();
  } catch {
    parsed = undefined;
  }
  if (!res.ok) {
    if (isErrorBody(parsed)) throw new ApiError(parsed.error.code, parsed.error.message, res.status);
    throw new ApiError("internal", `${method} ${API_BASE}${path}: ${res.status}`, res.status);
  }
  if (!guard(parsed)) throw new ApiError("internal", `${method} ${API_BASE}${path}: unexpected body`, res.status);
  return parsed;
}

const getJSON = <T>(path: string, guard: (v: unknown) => v is T): Promise<T> => call("GET", path, guard);

export const fetchSnapshot = (): Promise<Snapshot> => getJSON("/snapshot", isSnapshot);
export const fetchHealth = (): Promise<Health> => getJSON("/health", isHealth);

/** GET /ui/api/messages/{id}: the full text the proxy kept, caller envelope line first. */
export const fetchMessage = (id: string): Promise<MessageText> =>
  getJSON(`/messages/${encodeURIComponent(id)}`, isMessageText);

/** GET /ui/api/sessions/{id}/queue: the messages held for one session, head first. */
export const fetchQueue = (id: SessionId): Promise<Queue> =>
  getJSON(`/sessions/${encodeURIComponent(id)}/queue`, isQueue);

/** POST /ui/api/demo/pr, "New PR on repo A/B": 202 once the PR request is queued. */
export const postDemoPr = (repo: Repo): Promise<DemoPrResponse> =>
  call("POST", "/demo/pr", isDemoPrResponse, { repo });

/** POST /ui/api/demo/forget-sessions: clears that scenario's demo cache. */
export const postForgetSessions = (
  scenario: ForgetSessionsRequest["scenario"],
): Promise<ForgetSessionsResponse> => call("POST", "/demo/forget-sessions", isForgetSessionsResponse, { scenario });

/** What the event stream reports to the store. */
export interface StreamHandlers {
  open(): void;
  /** A data event with a valid id; `id` is the raw SSE id. */
  event<K extends Exclude<EventType, "resync">>(type: K, id: string, data: EventData[K]): void;
  resync(reason: string): void;
  /** The connection broke; `closed` means EventSource gave up (no retry). */
  error(closed: boolean): void;
}

export interface Stream {
  close(): void;
}

export type EventSourceCtor = new (url: string) => EventSource;

/**
 * Opens GET /ui/api/events?since=<seq>. EventSource reconnects on its own
 * after the server's `retry` (2 s) and sends Last-Event-ID, which the server
 * prefers over `since`.
 */
export function openEvents(
  since: number,
  h: StreamHandlers,
  ES: EventSourceCtor = EventSource,
): Stream {
  const es = new ES(`${API_BASE}/events?since=${since}`);
  es.onopen = () => h.open();
  es.onerror = () => h.error(es.readyState === 2 /* CLOSED */);
  for (const type of EVENT_TYPES) {
    es.addEventListener(type, (e) => {
      const msg = e as MessageEvent<string>;
      let data: unknown;
      try {
        data = JSON.parse(msg.data);
      } catch {
        data = undefined;
      }
      if (type === "resync") {
        h.resync(EVENT_GUARDS.resync(data) ? data.reason : "invalid");
        return;
      }
      if (!EVENT_GUARDS[type](data)) {
        // A malformed event is a contract break; start over from a snapshot.
        h.resync("invalid");
        return;
      }
      h.event(type, msg.lastEventId, data as EventData[typeof type]);
    });
  }
  return { close: () => es.close() };
}

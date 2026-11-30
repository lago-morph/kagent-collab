// The browser's only backend is the proxy, on the same origin
// (architecture/ui.md "Shape"). No credentials are sent or stored.
import {
  EVENT_GUARDS,
  EVENT_TYPES,
  isHealth,
  isSnapshot,
  type EventData,
  type EventType,
  type Health,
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

async function getJSON<T>(path: string, guard: (v: unknown) => v is T): Promise<T> {
  const res = await fetch(API_BASE + path, { credentials: "same-origin" });
  if (!res.ok) throw new Error(`GET ${API_BASE}${path}: ${res.status}`);
  const body: unknown = await res.json();
  if (!guard(body)) throw new Error(`GET ${API_BASE}${path}: unexpected body`);
  return body;
}

export const fetchSnapshot = (): Promise<Snapshot> => getJSON("/snapshot", isSnapshot);
export const fetchHealth = (): Promise<Health> => getJSON("/health", isHealth);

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

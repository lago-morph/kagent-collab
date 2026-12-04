// The one store's reducer (architecture/ui.md "State handling"): a snapshot,
// then SSE events applied in seq order. Pure; the live wiring is in live.ts.
import type { Health, LiveEvent, Snapshot } from "../api/types";

/** Same caps as the server: newest 2,000 edges and turns, newest 50 traces. */
export const EDGE_CAP = 2000;
export const TURN_CAP = 2000;
export const TRACE_CAP = 50;

/**
 * connecting: before the first snapshot; live: the stream is open;
 * reconnecting: the stream dropped and EventSource is retrying;
 * offline: the proxy does not answer (snapshot or health failed).
 */
export type Connection = "connecting" | "live" | "reconnecting" | "offline";

export interface State {
  /** The proxy's view model; null until the first snapshot. */
  view: Snapshot | null;
  /** A gap or another epoch was seen: the stream must restart from a snapshot. */
  resyncNeeded: boolean;
  connection: Connection;
  /** When the proxy last answered (ms since epoch), for "Offline, showing state as of". */
  lastContactAt: number | null;
  health: Health | null;
}

export type Action =
  | { type: "snapshot"; snapshot: Snapshot }
  | { type: "event"; event: LiveEvent }
  | { type: "connection"; connection: Connection }
  | { type: "contact"; at: number }
  | { type: "health"; health: Health };

export const initialState: State = {
  view: null,
  resyncNeeded: false,
  connection: "connecting",
  lastContactAt: null,
  health: null,
};

/** Replaces the item with the same key in place, or appends; then keeps the newest `cap`. */
function upsert<T>(list: T[], item: T, same: (a: T) => boolean, cap = Infinity): T[] {
  const i = list.findIndex(same);
  let next: T[];
  if (i >= 0) {
    next = list.slice();
    next[i] = item;
  } else {
    next = [...list, item];
  }
  return next.length > cap ? next.slice(next.length - cap) : next;
}

/** Applies one event's data to the view (no seq checks). */
export function applyEvent(v: Snapshot, ev: LiveEvent): Snapshot {
  switch (ev.type) {
    case "session":
      return { ...v, sessions: upsert(v.sessions, ev.data, (s) => s.id === ev.data.id) };
    case "edge":
      return { ...v, edges: upsert(v.edges, ev.data, (e) => e.id === ev.data.id, EDGE_CAP) };
    case "turn":
      return {
        ...v,
        turns: upsert(
          v.turns,
          ev.data,
          (t) => t.session === ev.data.session && t.taskId === ev.data.taskId,
          TURN_CAP,
        ),
      };
    case "kv":
      return { ...v, kv: upsert(v.kv, ev.data, (k) => k.store === ev.data.store) };
    case "objects":
      return { ...v, objects: ev.data };
    case "review":
      return { ...v, reviews: upsert(v.reviews, ev.data, (r) => r.id === ev.data.id) };
    case "denial":
      return { ...v, denials: upsert(v.denials, ev.data, (d) => d.id === ev.data.id) };
    case "caches":
      return { ...v, caches: ev.data };
    case "policy":
      return { ...v, policy: ev.data };
    case "warning":
      return { ...v, warnings: [...v.warnings, ev.data] };
    case "trace":
      return {
        ...v,
        recentTraces: upsert(v.recentTraces, ev.data, (t) => t.traceId === ev.data.traceId, TRACE_CAP),
      };
  }
}

export function reduce(state: State, action: Action): State {
  switch (action.type) {
    case "snapshot":
      return { ...state, view: action.snapshot, resyncNeeded: false };
    case "event": {
      const v = state.view;
      const ev = action.event;
      if (!v || state.resyncNeeded) return state;
      if (ev.epoch !== v.epoch) return { ...state, resyncNeeded: true };
      if (ev.seq <= v.seq) return state; // duplicate, or already in the snapshot
      if (ev.seq > v.seq + 1) return { ...state, resyncNeeded: true }; // gap
      return { ...state, view: { ...applyEvent(v, ev), seq: ev.seq } };
    }
    case "connection":
      return state.connection === action.connection ? state : { ...state, connection: action.connection };
    case "contact":
      return { ...state, lastContactAt: action.at };
    case "health":
      return { ...state, health: action.health };
  }
}

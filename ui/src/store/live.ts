// The live store: snapshot, then SSE, plus the health poll
// (architecture/ui.md "State handling" and "Reconnect"). Components read it
// with useSyncExternalStore (store.ts).
import {
  fetchHealth as defaultFetchHealth,
  fetchSnapshot as defaultFetchSnapshot,
  openEvents as defaultOpenEvents,
  parseEventId,
  type Stream,
  type StreamHandlers,
} from "../api/client";
import type { Health, LiveEvent, Snapshot } from "../api/types";
import { initialState, reduce, type Action, type State } from "./reducer";

/** Retry a failed snapshot every 2 s. */
export const SNAPSHOT_RETRY_MS = 2000;
/** Say "Reconnecting" after 5 s without the stream. */
export const RECONNECTING_AFTER_MS = 5000;
/** Poll /ui/api/health every 10 s. */
export const HEALTH_POLL_MS = 10000;

export interface LiveDeps {
  fetchSnapshot(): Promise<Snapshot>;
  fetchHealth(): Promise<Health>;
  openEvents(since: number, h: StreamHandlers): Stream;
  now(): number;
}

const defaultDeps: LiveDeps = {
  fetchSnapshot: defaultFetchSnapshot,
  fetchHealth: defaultFetchHealth,
  openEvents: (since, h) => defaultOpenEvents(since, h),
  now: () => Date.now(),
};

export class LiveStore {
  private state: State = initialState;
  private listeners = new Set<() => void>();
  private deps: LiveDeps;
  private stream: Stream | null = null;
  private streamOpen = false;
  /** Bumped on every (re)load; results from an older load are dropped. */
  private gen = 0;
  private snapshotTimer: ReturnType<typeof setTimeout> | undefined;
  private reconnectTimer: ReturnType<typeof setTimeout> | undefined;
  private healthTimer: ReturnType<typeof setInterval> | undefined;
  private running = false;

  constructor(deps: Partial<LiveDeps> = {}) {
    this.deps = { ...defaultDeps, ...deps };
  }

  getState = (): State => this.state;

  subscribe = (fn: () => void): (() => void) => {
    this.listeners.add(fn);
    return () => this.listeners.delete(fn);
  };

  dispatch(action: Action): void {
    const next = reduce(this.state, action);
    if (next === this.state) return;
    this.state = next;
    for (const fn of this.listeners) fn();
  }

  start(): void {
    if (this.running) return;
    this.running = true;
    void this.loadSnapshot();
    void this.pollHealth();
    this.healthTimer = setInterval(() => void this.pollHealth(), HEALTH_POLL_MS);
  }

  stop(): void {
    this.running = false;
    this.gen++;
    this.closeStream();
    clearTimeout(this.snapshotTimer);
    clearInterval(this.healthTimer);
  }

  private contact(): void {
    this.dispatch({ type: "contact", at: this.deps.now() });
  }

  private closeStream(): void {
    clearTimeout(this.reconnectTimer);
    this.reconnectTimer = undefined;
    this.stream?.close();
    this.stream = null;
    this.streamOpen = false;
  }

  /** GET the snapshot, apply it, and open the stream from its seq. */
  private async loadSnapshot(): Promise<void> {
    const gen = ++this.gen;
    this.closeStream();
    clearTimeout(this.snapshotTimer);
    let snap: Snapshot;
    try {
      snap = await this.deps.fetchSnapshot();
    } catch {
      if (gen !== this.gen) return;
      this.dispatch({ type: "connection", connection: "offline" });
      this.snapshotTimer = setTimeout(() => void this.loadSnapshot(), SNAPSHOT_RETRY_MS);
      return;
    }
    if (gen !== this.gen) return;
    this.dispatch({ type: "snapshot", snapshot: snap });
    this.contact();
    this.openStream(gen, snap.seq);
  }

  private openStream(gen: number, since: number): void {
    const current = () => gen === this.gen;
    this.stream = this.deps.openEvents(since, {
      open: () => {
        if (!current()) return;
        this.streamOpen = true;
        clearTimeout(this.reconnectTimer);
        this.reconnectTimer = undefined;
        this.contact();
        this.dispatch({ type: "connection", connection: "live" });
      },
      event: (type, id, data) => {
        if (!current()) return;
        const parsed = parseEventId(id);
        if (!parsed) {
          void this.loadSnapshot();
          return;
        }
        this.dispatch({ type: "event", event: { ...parsed, type, data } as LiveEvent });
        this.contact();
        this.dispatch({ type: "connection", connection: "live" });
        if (this.state.resyncNeeded) void this.loadSnapshot();
      },
      // The server ends the stream after resync; a new EventSource from the
      // fresh snapshot's seq avoids replaying the stale Last-Event-ID.
      resync: () => {
        if (current()) void this.loadSnapshot();
      },
      error: (closed) => {
        if (!current()) return;
        this.streamOpen = false;
        if (closed) {
          // EventSource gave up (an HTTP error, not a dropped connection).
          void this.loadSnapshot();
          return;
        }
        if (this.reconnectTimer !== undefined) return;
        this.reconnectTimer = setTimeout(() => {
          if (!current()) return;
          if (this.state.connection !== "offline") {
            this.dispatch({ type: "connection", connection: "reconnecting" });
          }
          void this.pollHealth();
        }, RECONNECTING_AFTER_MS);
      },
    });
  }

  private async pollHealth(): Promise<void> {
    try {
      const health = await this.deps.fetchHealth();
      if (!this.running) return;
      this.dispatch({ type: "health", health });
      this.contact();
      // The proxy answers again and the stream catches up. Without a stream,
      // the snapshot retry is still failing, so it stays offline.
      if (this.state.connection === "offline" && this.stream) {
        this.dispatch({ type: "connection", connection: this.streamOpen ? "live" : "reconnecting" });
      }
    } catch {
      if (!this.running) return;
      this.dispatch({ type: "connection", connection: "offline" });
    }
  }
}

// Fixtures for Vitest and Playwright. The base shapes are T9's Go-written
// samples (test/fixtures/ui-types/), so mocks stay in the contract.
import type { Health, RecentTrace, Session, Snapshot } from "../src/api/types";
import emptySnapshot from "../../test/fixtures/ui-types/snapshot-empty.json" with { type: "json" };
import sampleHealth from "../../test/fixtures/ui-types/health.json" with { type: "json" };

export const EPOCH = "0123456789abcdef";
export const GRAFANA = "http://localhost:3000/grafana";

const clone = <T>(v: T): T => JSON.parse(JSON.stringify(v)) as T;

export const traceA: RecentTrace = {
  traceId: "4bf92f3577b34da6a3ce929d0e0e4736",
  root: "POST /agents/kagent/echo-a",
  start: "2026-11-30T17:04:02.000Z",
  error: false,
};
export const traceB: RecentTrace = {
  traceId: "0af7651916cd43dd8448eb211c80319c",
  root: "POST /agents/kagent/echo-b",
  start: "2026-11-30T17:04:11.000Z",
  error: true,
};

export function session(id: string, agent: string): Session {
  return {
    id,
    agent,
    name: `${agent.split("/")[1]}-${id.slice(0, 8)}`,
    createdBy: "visualizer",
    depth: 0,
    state: "idle",
    queueDepth: 0,
    retrying: false,
    createdAt: "2026-11-30T17:04:02.000Z",
    lastTraceId: traceA.traceId,
  };
}

/** A phase 0 (foundations) snapshot: no collab objects, nothing in scenarios. */
export function phase0Snapshot(over: Partial<Snapshot> = {}): Snapshot {
  const s = clone(emptySnapshot) as Snapshot;
  return {
    ...s,
    seq: 3,
    catalog: { ...s.catalog, agents: ["kagent/echo-a", "kagent/echo-b"] },
    sessions: [
      session("3f2a9c1e-0b7d-4e2a-9f10-6c1d2e3f4a5b", "kagent/echo-a"),
      session("7c9e6679-7425-40de-944b-e07fc1f90ae7", "kagent/echo-a"),
    ],
    recentTraces: [traceA, traceB],
    ...over,
  };
}

/** Every backend ok. */
export function healthOk(over: Partial<Health> = {}): Health {
  const h = clone(sampleHealth) as Health;
  for (const c of Object.values(h.checks)) {
    c.ok = true;
    delete c.detail;
  }
  return { ...h, ok: true, grafanaBaseUrl: GRAFANA, ...over };
}

/** otel-lgtm down, as in T9's health sample. */
export function healthTelemetryDown(): Health {
  return clone(sampleHealth) as Health;
}

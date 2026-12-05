// @vitest-environment node
// contract: ui/types (Vitest half). The Go half
// (internal/admin/uitypes_contract_test.go) writes test/fixtures/ui-types/ from
// the Go structs and fails on drift; this half parses every file with the TS
// guards, so a renamed, retyped, added or removed field fails here.
import { readdirSync, readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { parseEventId } from "./client";
import { shortId } from "./envelope";
import {
  EVENT_GUARDS,
  EVENT_TYPES,
  HEALTH_CHECKS,
  isDemoPrResponse,
  isErrorBody,
  isForgetSessionsResponse,
  isHealth,
  isMessageText,
  isQueue,
  isSnapshot,
  type DemoCaches,
  type DemoPrResponse,
  type EventType,
  type Queue,
  type Review,
  type Snapshot,
} from "./types";
import { sentText } from "../components/DemoControls/text";
import { loopGuardText } from "../components/labels";
import { cachedSessionIds } from "../store/reducer";
import { reviewsByRepo } from "../store/selectors";

const DIR = new URL("../../../test/fixtures/ui-types/", import.meta.url);
const read = (name: string): unknown => JSON.parse(readFileSync(new URL(name, DIR), "utf8"));

describe("contract: ui/types", () => {
  const files = readdirSync(DIR).filter((f) => f.endsWith(".json"));

  it("has a fixture for every event type and nothing unknown", () => {
    const events = files.filter((f) => f.startsWith("event-")).map((f) => f.slice(6, -5));
    expect(events.sort()).toEqual([...EVENT_TYPES].sort());
    const known = new Set([
      ...EVENT_TYPES.map((t) => `event-${t}.json`),
      "snapshot.json",
      "snapshot-empty.json",
      "health.json",
      "message.json",
      "queue.json",
      "error.json",
      "demo-pr.json",
      "demo-forget-sessions.json",
    ]);
    expect(files.filter((f) => !known.has(f))).toEqual([]);
  });

  it.each(["snapshot.json", "snapshot-empty.json"])("%s is a Snapshot", (f) => {
    expect(isSnapshot(read(f))).toBe(true);
  });

  it.each(EVENT_TYPES.map((t) => [t]))("event-%s.json is {id, event, data} with typed data", (type) => {
    const e = read(`event-${type}.json`) as { id: string; event: EventType; data: unknown };
    expect(Object.keys(e).sort()).toEqual(["data", "event", "id"]);
    expect(e.event).toBe(type);
    expect(EVENT_GUARDS[type as EventType](e.data)).toBe(true);
    if (type === "resync") expect(e.id).toBe(""); // resync carries no id
    else expect(parseEventId(e.id)).not.toBeNull();
  });

  it("health.json is a Health with the five checks", () => {
    const h = read("health.json");
    expect(isHealth(h)).toBe(true);
    expect(Object.keys((h as { checks: object }).checks).sort()).toEqual([...HEALTH_CHECKS].sort());
  });

  it("message.json, queue.json and error.json", () => {
    expect(isMessageText(read("message.json"))).toBe(true);
    expect(isQueue(read("queue.json"))).toBe(true);
    expect(isErrorBody(read("error.json"))).toBe(true);
  });

  it("demo-pr.json and demo-forget-sessions.json, the demo controls' answers", () => {
    expect(isDemoPrResponse(read("demo-pr.json"))).toBe(true);
    expect(isForgetSessionsResponse(read("demo-forget-sessions.json"))).toBe(true);
    const pr = read("demo-pr.json") as Record<string, unknown>;
    expect(isDemoPrResponse({ ...pr, repo: "C" })).toBe(false);
    expect(isDemoPrResponse({ ...pr, queuePosition: "1" })).toBe(false);
  });

  // Phase 1 (A2A): the PR view reads these fields from the Go samples.
  it("event-review.json and event-caches.json feed the PR view", () => {
    const review = (read("event-review.json") as { data: Review }).data;
    expect(reviewsByRepo([review]).get("A")?.map((r) => r.pr)).toEqual([101]);
    expect(`review-item-${review.repo.toLowerCase()}-${review.pr}`).toBe("review-item-a-101");
    const caches = (read("event-caches.json") as { data: DemoCaches }).data;
    expect(Object.keys(caches.repos).sort()).toEqual(["A", "B"]);
    expect(cachedSessionIds(caches).has(caches.repos.A!)).toBe(true);
  });

  it("demo-pr.json gives the toast's 'queued n' from queuePosition", () => {
    const r = read("demo-pr.json") as DemoPrResponse;
    expect(sentText(r)).toBe(`Sent PR #${r.pr} to ${shortId(r.sessionId)}, queued ${r.queuePosition}`);
  });

  it("the snapshot's refused edge carries the loop-guard fields the row text needs", () => {
    const snap = read("snapshot.json") as Snapshot;
    const refused = snap.edges.find((e) => e.status === "refused");
    expect(refused?.loopGuard).toBeDefined();
    expect(loopGuardText(refused!.loopGuard!)).toBe("Loop guard: depth 9 > max 8, not sent");
    const queue = read("queue.json") as Queue;
    expect(queue.items[0].attempts).toBeGreaterThan(0); // the head, being retried
  });

  it("the guards reject drift", () => {
    const snap = read("snapshot.json") as Record<string, unknown>;
    expect(isSnapshot({ ...snap, extra: 1 })).toBe(false);
    const noSeq = { ...snap };
    delete noSeq.seq;
    expect(isSnapshot(noSeq)).toBe(false);
    expect(isSnapshot({ ...snap, phase: "0" })).toBe(false);
  });
});

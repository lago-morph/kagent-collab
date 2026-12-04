// unit: ui/live-store — snapshot then SSE from its seq, resync on the server's
// resync, on a gap and on a new epoch, and the connection states.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { openEvents, type EventSourceCtor } from "../api/client";
import type { Health, Snapshot } from "../api/types";
import { FakeEventSource } from "../../tests/fakeEventSource";
import { EPOCH, healthOk, phase0Snapshot, traceA } from "../../tests/fixtures";
import { LiveStore, RECONNECTING_AFTER_MS, SNAPSHOT_RETRY_MS } from "./live";

const ES = FakeEventSource as unknown as EventSourceCtor;
const tr = (n: number) => ({ ...traceA, traceId: String(n).padStart(32, "0") });

function setup(snapshots: (Snapshot | Error)[], health: () => Promise<Health> = async () => healthOk()) {
  const fetchSnapshot = vi.fn(async () => {
    const next = snapshots.length > 1 ? snapshots.shift()! : snapshots[0];
    if (next instanceof Error) throw next;
    return next;
  });
  const store = new LiveStore({
    fetchSnapshot,
    fetchHealth: vi.fn(health),
    openEvents: (since, h) => openEvents(since, h, ES),
    now: () => Date.parse("2026-11-30T17:04:52.000Z"),
  });
  return { store, fetchSnapshot };
}

describe("unit: ui/live-store", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    FakeEventSource.reset();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("loads the snapshot, then opens the stream from its seq and goes live", async () => {
    const { store } = setup([phase0Snapshot({ seq: 3 })]);
    store.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(store.getState().view?.seq).toBe(3);
    const es = FakeEventSource.last();
    expect(es.url).toBe("/ui/api/events?since=3");
    es.open();
    expect(store.getState().connection).toBe("live");
    es.emit("trace", `${EPOCH}.4`, tr(4));
    expect(store.getState().view?.seq).toBe(4);
    store.stop();
  });

  it("on resync closes the stream, refetches the snapshot and reopens from the new seq", async () => {
    const { store, fetchSnapshot } = setup([
      phase0Snapshot({ seq: 3 }),
      phase0Snapshot({ epoch: "feedfacecafebeef", seq: 1, recentTraces: [] }),
    ]);
    store.start();
    await vi.advanceTimersByTimeAsync(0);
    const first = FakeEventSource.last();
    first.emit("resync", "", { reason: "epoch" });
    await vi.advanceTimersByTimeAsync(0);
    expect(first.closed).toBe(true);
    expect(fetchSnapshot).toHaveBeenCalledTimes(2);
    expect(store.getState().view?.epoch).toBe("feedfacecafebeef");
    expect(FakeEventSource.last().url).toBe("/ui/api/events?since=1");
    store.stop();
  });

  it("resyncs on a gap and on an event from another epoch", async () => {
    const { store, fetchSnapshot } = setup([phase0Snapshot({ seq: 3 })]);
    store.start();
    await vi.advanceTimersByTimeAsync(0);
    FakeEventSource.last().emit("trace", `${EPOCH}.9`, tr(9));
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchSnapshot).toHaveBeenCalledTimes(2);
    expect(FakeEventSource.instances).toHaveLength(2);
    FakeEventSource.last().emit("trace", `other.4`, tr(4));
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchSnapshot).toHaveBeenCalledTimes(3);
    expect(FakeEventSource.instances[0].closed).toBe(true);
    expect(FakeEventSource.instances[1].closed).toBe(true);
    store.stop();
  });

  it("says reconnecting 5 s after the stream drops, and live again when it reopens", async () => {
    const { store } = setup([phase0Snapshot()]);
    store.start();
    await vi.advanceTimersByTimeAsync(0);
    const es = FakeEventSource.last();
    es.open();
    es.fail(false);
    await vi.advanceTimersByTimeAsync(RECONNECTING_AFTER_MS - 1);
    expect(store.getState().connection).toBe("live");
    await vi.advanceTimersByTimeAsync(1);
    expect(store.getState().connection).toBe("reconnecting");
    es.open();
    expect(store.getState().connection).toBe("live");
    store.stop();
  });

  it("is offline while the snapshot fails, retrying every 2 s", async () => {
    const { store, fetchSnapshot } = setup([new Error("down"), new Error("down"), phase0Snapshot()]);
    store.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(store.getState().connection).toBe("offline");
    await vi.advanceTimersByTimeAsync(SNAPSHOT_RETRY_MS);
    expect(fetchSnapshot).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(SNAPSHOT_RETRY_MS);
    expect(fetchSnapshot).toHaveBeenCalledTimes(3);
    expect(store.getState().view).not.toBeNull();
    FakeEventSource.last().open();
    expect(store.getState().connection).toBe("live");
    store.stop();
  });

  it("is offline when health fails, keeping the last state and its time", async () => {
    let healthUp = true;
    const { store } = setup([phase0Snapshot()], async () => {
      if (!healthUp) throw new Error("down");
      return healthOk();
    });
    store.start();
    await vi.advanceTimersByTimeAsync(0);
    FakeEventSource.last().open();
    healthUp = false;
    await vi.advanceTimersByTimeAsync(10000);
    expect(store.getState().connection).toBe("offline");
    expect(store.getState().view).not.toBeNull();
    expect(store.getState().lastContactAt).toBe(Date.parse("2026-11-30T17:04:52.000Z"));
    store.stop();
  });

  it("restarts from a snapshot when EventSource gives up", async () => {
    const { store, fetchSnapshot } = setup([phase0Snapshot()]);
    store.start();
    await vi.advanceTimersByTimeAsync(0);
    FakeEventSource.last().fail(true);
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchSnapshot).toHaveBeenCalledTimes(2);
    expect(FakeEventSource.instances).toHaveLength(2);
    store.stop();
  });
});

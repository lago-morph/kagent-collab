// unit: ui/sse-id — SSE id parsing, and how the stream reports events.
import { describe, expect, it, vi } from "vitest";
import { openEvents, parseEventId, type EventSourceCtor, type StreamHandlers } from "./client";
import { FakeEventSource } from "../../tests/fakeEventSource";

const ES = FakeEventSource as unknown as EventSourceCtor;

describe("unit: ui/sse-id", () => {
  it("parses <epoch>.<seq>", () => {
    expect(parseEventId("0123456789abcdef.11")).toEqual({ epoch: "0123456789abcdef", seq: 11 });
    expect(parseEventId("a.0")).toEqual({ epoch: "a", seq: 0 });
  });

  it.each(["", "abc", ".5", "abc.", "abc.-1", "abc.1.5x", "abc.1e3", "abc.99999999999999999999"])(
    "rejects %j",
    (id) => {
      expect(parseEventId(id)).toBeNull();
    },
  );
});

describe("unit: ui/stream", () => {
  const handlers = () =>
    ({ open: vi.fn(), event: vi.fn(), resync: vi.fn(), error: vi.fn() }) satisfies StreamHandlers;

  it("opens /ui/api/events?since=<seq> and passes typed events with their id", () => {
    const h = handlers();
    openEvents(7, h, ES);
    const es = FakeEventSource.last();
    expect(es.url).toBe("/ui/api/events?since=7");
    es.open();
    es.emit("trace", "e.8", { traceId: "ab", root: "r", start: "2026-11-30T17:04:11.123Z", error: false });
    expect(h.open).toHaveBeenCalled();
    expect(h.event).toHaveBeenCalledWith("trace", "e.8", expect.objectContaining({ traceId: "ab" }));
  });

  it("reports resync with its reason, and a malformed event as a resync", () => {
    const h = handlers();
    openEvents(0, h, ES);
    const es = FakeEventSource.last();
    es.emit("resync", "", { reason: "epoch" });
    es.emit("trace", "e.1", { traceId: 1 });
    expect(h.resync.mock.calls).toEqual([["epoch"], ["invalid"]]);
    expect(h.event).not.toHaveBeenCalled();
  });

  it("reports errors with whether EventSource gave up", () => {
    const h = handlers();
    const s = openEvents(0, h, ES);
    const es = FakeEventSource.last();
    es.fail(false);
    es.fail(true);
    expect(h.error.mock.calls).toEqual([[false], [true]]);
    s.close();
    expect(es.closed).toBe(true);
  });
});

// unit: ui/envelope — the caller envelope line is split off for display;
// nothing else in the text changes. Also the loop-guard row text.
import { describe, expect, it } from "vitest";
import { loopGuardText } from "../components/labels";
import { parseEnvelope, shortId, splitEnvelope } from "./envelope";

describe("unit: ui/envelope", () => {
  it("parses a send, a reply and a channel delivery line", () => {
    expect(
      parseEnvelope("[collab] from agent=kagent/echo-a session=3f2a9c1e-0b7d kind=send message=m1"),
    ).toEqual({ agent: "kagent/echo-a", session: "3f2a9c1e-0b7d", kind: "send", message: "m1" });
    expect(
      parseEnvelope(
        "[collab] from agent=kagent/echo-b session=s2 kind=reply message=m2 in_reply_to=m1 task=t9",
      ),
    ).toMatchObject({ kind: "reply", inReplyTo: "m1", task: "t9" });
    expect(
      parseEnvelope("[collab] from agent=external session=- kind=channel message=m3 channel=kagent/platform-incidents"),
    ).toMatchObject({ agent: "external", session: "-", channel: "kagent/platform-incidents" });
    expect(parseEnvelope("[collab] from agent=x")).toBeNull();
    expect(parseEnvelope("hello")).toBeNull();
  });

  it("strips the envelope line and the blank line after it, and keeps the rest byte for byte", () => {
    const body = "Reviewed PR #101.\n\n  - keep  spacing \n";
    const { envelope, body: rest } = splitEnvelope(
      `[collab] from agent=kagent/pr-reviewer session=s kind=reply message=r1 in_reply_to=m1 task=t\n\n${body}`,
    );
    expect(envelope?.inReplyTo).toBe("m1");
    expect(rest).toBe(body);
  });

  it("leaves text without an envelope unchanged", () => {
    for (const text of ["", "plain", '{"repo":"A","pr":101}', "[collab] not an envelope\n\nx"]) {
      expect(splitEnvelope(text)).toEqual({ envelope: null, body: text });
    }
  });

  it("words loop-guard stops as ui-spec §4.2 does", () => {
    expect(loopGuardText({ limit: "max_depth", value: 9, max: 8, rootId: "r" })).toBe(
      "Loop guard: depth 9 > max 8, not sent",
    );
    expect(loopGuardText({ limit: "max_fanout_per_root", value: 65, max: 64, rootId: "r" })).toBe(
      "Loop guard: 65 sessions under one root > max 64, not sent",
    );
  });

  it("shortId is the last 8 hex characters of the session UUID", () => {
    expect(shortId("6f1c2a9e-1234-4abc-8def-0123456789ab")).toBe("456789ab");
  });

  it("two UUIDv7 sessions created in the same minute get different short IDs (kc-dtf.21)", () => {
    const a = "01a243a6-1f20-7c3e-9a51-3b7e0c4d2f19";
    const b = "01a243a6-9b04-7d81-b2c6-e85f17a90c63";
    expect(a.slice(0, 8)).toBe(b.slice(0, 8));
    expect(shortId(a)).toBe("0c4d2f19");
    expect(shortId(b)).toBe("17a90c63");
  });
});

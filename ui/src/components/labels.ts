// Display labels shared by the scenario views (ui-spec §4.1, §4.2).
import { shortId } from "../api/envelope";
import { splitRef } from "../api/links";
import type { AgentRef, Edge, Endpoint, LoopGuard, Session } from "../api/types";

/** Who created a session (ui-spec §4.1): the visualizer's role, channel setup, or the calling session. */
export function creatorLabel(s: Session, prAgent: AgentRef | null): string {
  switch (s.createdBy) {
    case "visualizer":
      // A caller first seen from a kagent UI chat also reads "visualizer" (no better fact exists).
      return s.agent === prAgent ? "webhook handler" : "visualizer";
    case "channel-setup":
      return "channel setup";
    case "a2a_send":
      return s.parentSessionId ? `a2a_send from ${shortId(s.parentSessionId)}` : "a2a_send";
  }
}

/** "pr-reviewer 3f2a91c0", "visualizer", or "pr-reviewer (new session)". */
export function endpointLabel(ep: Endpoint): string {
  if (ep.actor === "visualizer") return "visualizer";
  const name = ep.agent ? splitRef(ep.agent)[1] : "?";
  return ep.session ? `${name} ${shortId(ep.session)}` : `${name} (new session)`;
}

/** The target of an activity row; a reply to the visualizer names the role it played. */
export function targetLabel(e: Edge, prAgent: AgentRef | null): string {
  if (e.kind === "reply" && e.to.actor === "visualizer") {
    return e.from.agent && e.from.agent === prAgent ? "reply to webhook handler" : "reply to visualizer";
  }
  return endpointLabel(e.to);
}

/** "Loop guard: depth 9 > max 8, not sent" (ui-spec §4.2). */
export function loopGuardText(g: LoopGuard): string {
  return g.limit === "max_depth"
    ? `Loop guard: depth ${g.value} > max ${g.max}, not sent`
    : `Loop guard: ${g.value} sessions under one root > max ${g.max}, not sent`;
}

// The demo controls' toast texts (ui-spec §3, §7).
import { ApiError } from "../../api/client";
import { shortId } from "../../api/envelope";
import type { DemoPrResponse } from "../../api/types";

export const FORGET_DISABLED_TIP =
  "Disabled while a PR session has queued messages: the proxy never drops a message, so wait until the queues drain.";

/** The toast for an accepted PR request ("Sent PR #103 to 3f2a91c0, queued 2"). */
export function sentText(r: DemoPrResponse): string {
  const to = r.created ? `new session ${shortId(r.sessionId)}` : shortId(r.sessionId);
  return `Sent PR #${r.pr} to ${to}${r.queuePosition > 0 ? `, queued ${r.queuePosition}` : ""}`;
}

/** The error toast for each shared error code ("A control request fails"). */
export function errorText(err: unknown, agentName: string): string {
  if (!(err instanceof ApiError)) return `Request failed: ${String(err)}`;
  const m = err.message;
  switch (err.code) {
    case "invalid_argument":
      return `Request rejected (invalid_argument): ${m}`;
    case "not_found":
      return `${agentName} not found (not_found): ${m}`;
    case "failed_precondition":
      return `Not possible right now (failed_precondition): ${m}`;
    case "unavailable":
      return `controller unreachable (unavailable): ${m}`;
    case "unreachable":
      return "Proxy unreachable: the request was not sent";
    default:
      return `Proxy error (${err.code}): ${m}`;
  }
}

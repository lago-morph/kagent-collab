// Display helpers for message text (ui-spec §4.2). The caller envelope line
// (glossary "caller envelope") is stripped from what is shown and shown as
// the sender instead. Nothing else in the text is changed: model output is
// shown as the proxy kept it.
import type { AgentRef, MessageId, SessionId } from "./types";

export const ENVELOPE_PREFIX = "[collab] ";

/** The fields of one caller envelope line. */
export interface Envelope {
  agent: AgentRef | "external";
  session: SessionId | "-";
  kind: string;
  message: MessageId;
  channel?: AgentRef;
  inReplyTo?: MessageId;
  task?: string;
}

/** Parses `[collab] from agent=... session=... kind=... message=...[ channel=...][ in_reply_to=... task=...]`. */
export function parseEnvelope(line: string): Envelope | null {
  if (!line.startsWith(ENVELOPE_PREFIX + "from ")) return null;
  const fields = new Map<string, string>();
  for (const part of line.slice(ENVELOPE_PREFIX.length + 5).split(" ")) {
    const eq = part.indexOf("=");
    if (eq > 0) fields.set(part.slice(0, eq), part.slice(eq + 1));
  }
  const agent = fields.get("agent");
  const session = fields.get("session");
  const kind = fields.get("kind");
  const message = fields.get("message");
  if (!agent || !session || !kind || !message) return null;
  return {
    agent,
    session,
    kind,
    message,
    channel: fields.get("channel"),
    inReplyTo: fields.get("in_reply_to"),
    task: fields.get("task"),
  };
}

/**
 * Splits a message's text into its caller envelope and the rest. The proxy's
 * full text is the envelope line, a blank line, then the body
 * (architecture/ui.md, GET /ui/api/messages/{id}); text without an envelope
 * line comes back unchanged.
 */
export function splitEnvelope(text: string): { envelope: Envelope | null; body: string } {
  const nl = text.indexOf("\n");
  const first = nl < 0 ? text : text.slice(0, nl);
  const envelope = parseEnvelope(first);
  if (!envelope) return { envelope: null, body: text };
  let rest = nl < 0 ? "" : text.slice(nl + 1);
  if (rest.startsWith("\n")) rest = rest.slice(1);
  return { envelope, body: rest };
}

/**
 * The glossary's short_id: the last 8 hex characters of a session UUID.
 * kagent session IDs are UUIDv7, whose first 48 bits are a millisecond
 * timestamp, so the first 8 hex characters are shared by sessions created
 * within about a minute of each other; the last 8 are random. Same rule as
 * the proxy's mcp.ShortID.
 */
export const shortId = (id: string): string => id.replaceAll("-", "").slice(-8);

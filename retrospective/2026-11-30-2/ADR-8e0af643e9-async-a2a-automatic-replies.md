# ADR: Session-to-session A2A is asynchronous with automatic replies detected by GetTask polling

- **ID**: ADR-8e0af643e9
- **Status**: Draft (not yet adopted to docs/adr/)
- **Date**: 2026-11-30
- **Source retrospective**: ../2026-11-30-2.md
- **PRs covered**: #2

## Context

v0.2 made `a2a_send` wait for a reply within a 25 s tool budget, which breaks for any real agent turn. The owner first chose explicit replies, then reversed: an automatic reply is "the natural semantics of A2A". kagent links each message to its task, stores the turn's output on that task, and exposes it through `GetTask`. Spikes measured:
- push notifications are off by default (`push.allowHttp` and `allowPrivateNetworks` are false);
- a busy session rejects a send immediately with `-32004`;
- CreateSession takes 95 ms.

## Decision

`a2a_send` returns immediately, the proxy polls kagent's `GetTask` for the callee's task, and when it ends the proxy delivers the callee's output into the caller's session as a reply carrying `in_reply_to`, queueing per session while the target is busy.

## Alternatives considered

- **Synchronous send with a wait budget**: rejected. Turns outlast MCP timeouts.
- **Explicit replies via `a2a_send`**: briefly chosen, then reversed in favour of A2A's own semantics.
- **Push callbacks**: noted as the core path. Not used, because the demo install can't enable them safely.

## Consequences

- The proxy keeps a small in-memory per-session queue (retry about every 3 s on `-32004`). Nothing survives a restart, which is acceptable for the demo.
- A reply never earns a reply, which prevents loops. Specialists that ignore a message reply "not processing this message".
- The spec lists inbound session queues as a core change.

## References

- [`../2026-11-30-2.md`](../2026-11-30-2.md)
- `ai/architecture/a2a.md`; `ai/spikes/README.md` (CreateSession, send and busy rows).
- PR #2.

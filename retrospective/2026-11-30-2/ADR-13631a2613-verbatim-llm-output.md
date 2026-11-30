# ADR: The collab proxy forwards LLM output verbatim and unsanitized

- **ID**: ADR-13631a2613
- **Status**: Draft (not yet adopted to docs/adr/)
- **Date**: 2026-11-30
- **Source retrospective**: ../2026-11-30-2.md
- **PRs covered**: #2

## Context

Phase-0 spikes showed that kagent stores a Claude-harness reply as one artifact split into dozens of text parts (37 for three sentences). A doc fix had told the proxy to concatenate them, and an older rule stripped a model-written leading `[collab]` line. The owner ruled: "Don't mess with results from llm calls." When tool-call and tool-result `data` parts turned out to appear on both harnesses, and they can contain claim URLs and KV values, the owner further decided to include return information verbatim, without trying to sanitize.

## Decision

The proxy never alters results from LLM calls: automatic replies, send bodies and channel payloads carry every part exactly as kagent returned it, including tool-call and tool-result data parts, with only the proxy's own envelope part added in front.

## Alternatives considered

- **Join text fragments into one part**: rejected. It alters the output.
- **Forward text artifacts only, dropping tool data parts**: rejected by the owner, although the lead recommended it.
- **Strip or quote spoofed `[collab]` lines**: rejected. It alters model text; spoofing is an accepted gap in a non-secure demo.

## Consequences

- Display layers (the visualizer, tests) may concatenate text for display only.
- Replies can be large and can carry claim URLs or KV values to the caller session.
- Behaviour doesn't depend on the harness's chunking.

## References

- [`../2026-11-30-2.md`](../2026-11-30-2.md)
- `ai/architecture/a2a.md` ("How replies work"); `ai/owner-decisions.md` (A2A section); `ai/spikes/README.md` (rows on fragmentation).
- PR #2.

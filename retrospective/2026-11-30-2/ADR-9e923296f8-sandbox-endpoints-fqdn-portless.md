# ADR: Every endpoint used from inside a Substrate session is an FQDN, and signed URLs use a portless host

- **ID**: ADR-9e923296f8
- **Status**: Draft (not yet adopted to docs/adr/)
- **Date**: 2026-11-30
- **Source retrospective**: ../2026-11-30-2.md
- **PRs covered**: #2

## Context

Three phase-0 spikes failed for the same two reasons:
1. Inside the gVisor sandbox, short Service names (`x.ns.svc`) don't resolve. RustFS gave "bad address", and runtime OTLP export failed with no trace of it in the egress logs.
2. The Substrate egress gateway (agentgateway) forwards with the port stripped from `Host`. So a SigV4-presigned URL for `rustfs…:9000` got 403, while the same URL worked from a plain pod.

## Decision

Any URL a session uses (telemetry, RustFS, the proxy) is written as `<svc>.<ns>.svc.cluster.local`, and any URL whose signature covers the Host header is served on the default port, because the sandbox can't resolve short names and the egress gateway strips the Host port.

## Alternatives considered

- **Sign with a portless host but connect to :9000**: rejected. It needs a custom signer, and the connection URL and the signed host would diverge.
- **Proxy every download through the collab proxy**: rejected. Presigned GET straight from RustFS works once the port is 80, and keeps bytes off the proxy.

## Consequences

- Our own Service `collab-rustfs` (ate-system, 80 → 9000) and an EgressPolicy origin on its FQDN.
- Telemetry endpoints in `runtimeDefaults.telemetry` use FQDNs and http/protobuf.
- A docs-lint check (retro R10) can enforce this mechanically.

## References

- [`../2026-11-30-2.md`](../2026-11-30-2.md)
- `ai/spikes/README.md` (presigned GET in a session, trace continuity after the fix); `ai/architecture/object-store.md`; `ai/architecture/observability.md`.
- PR #2.

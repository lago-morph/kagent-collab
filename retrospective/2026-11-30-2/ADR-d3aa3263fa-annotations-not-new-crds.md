# ADR: Settings that belong on an existing kagent CRD are annotations on it, not new CRDs

- **ID**: ADR-d3aa3263fa
- **Status**: Draft (not yet adopted to docs/adr/)
- **Date**: 2026-11-30
- **Source retrospective**: ../2026-11-30-2.md
- **PRs covered**: #2

## Context

The prototype must show how new collaboration settings fit kagent's object model without changing kagent core. The v0.2 review (k8s-api reviewer, consensus T2) recommended replacing the `collab.kagent.dev/access` annotation on `Agent` with a separate `AgentAccessPolicy` CRD. Its arguments were admission validation, status, and protection from `UpdateAgent` rewrites. The owner rejected it: "I don't want to create new CRDs just because we can't write anything to the old CRDs. It would fuck up the model." The annotation marks exactly where a field would go once the change is in core.

## Decision

For the prototype, any setting that would naturally be a field of an existing kagent CRD (such as the A2A access rules on Agent) is written as an annotation on that CRD, and new CRDs are created only for genuinely new objects (Channel, KVStore, ObjectStore).

## Alternatives considered

- **A policy-attachment CRD (`AgentAccessPolicy` with `targetRef`)**: rejected. It distorts the proposed object model that maintainers are meant to evaluate.
- **A field in a forked kagent CRD**: rejected. The prototype adds no core changes.

## Consequences

- Easier: the demo shows the intended shape directly, and moving to core is "annotation becomes field".
- Harder: there is no admission validation, because CEL can't parse YAML in an annotation. An invalid annotation grants nothing and raises a Warning Event. That is accepted for a demo.
- New CRDs follow kagent naming (plain nouns, `categories=kagent`).

## References

- [`../2026-11-30-2.md`](../2026-11-30-2.md): the source retrospective.
- `ai/owner-decisions.md` ("Object model"); `ai/reviews/consensus/T2.md` (the overruled proposal).
- PR #2.

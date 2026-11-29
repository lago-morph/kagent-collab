# kagent-collab

A demo of collaboration primitives for kagent (sessions talking to sessions, channels, KV and object stores). The design lives in `ai/`.

## Rules for all work in this repo

- **Read `ai/owner-decisions.md` first.** It is the source of truth; where any other doc disagrees, it wins.
- **Use the names in `ai/glossary.md`.** All specs, code, manifests, tests, prompts and other work use its names exactly: objects, fields, tools, config keys, telemetry names, cluster resources and phases. If you need a new name, add it to the glossary first, then use it.
- Then read `ai/spec.md` (what the demo does), `ai/ui-spec.md` (the visualizer), `ai/architecture/` (one file per component) and `ai/deployment-spec.md` (laptop and EC2).
- This is a controlled demo, not a production system: don't add fallback states, background completion or recovery paths. If something breaks, the demo breaks.
- When you refer to a phase, say what it is, for example "phase 5 (objects)", not just the number.
- Write in plain, readable English.

# kagent-collab

A demo of collaboration primitives for kagent (sessions talking to sessions, channels, KV and object stores). The design lives in `ai/`.

## Rules for all work in this repo

- **Read `ai/owner-decisions.md` first.** It is the source of truth; where any other doc disagrees, it wins.
- **Use the names in `ai/glossary.md`.** All specs, code, manifests, tests, prompts and other work use its names exactly: objects, fields, tools, config keys, telemetry names, cluster resources and phases. If you need a new name, add it to the glossary first, then use it.
- Then read `ai/spec.md` (what the demo does), `ai/ui-spec.md` (the visualizer), `ai/architecture/` (one file per component) and `ai/deployment-spec.md` (laptop and EC2).
- This is a controlled demo, not a production system: don't add fallback states, background completion or recovery paths. If something breaks, the demo breaks.
- When you refer to a phase, say what it is, for example "phase 5 (objects)", not just the number.
- Write in plain, readable English.
- **Never alter results from LLM calls.** Forward model output and replies verbatim (all parts, unsanitized).

## Working the beads

- **Track every unit of work as a bead** under its epic: claim it before starting, put results in its **notes** (objective, verdict, numbers, gotchas, evidence), then close it.
- **Order.** Run `bd ready`, skip epics, take the highest priority first, and follow dependencies. The phases run one after another: phase 0 (foundations), 1 (A2A), 2 (KV), 3 (channels), 4 (enforcement for A2A, KV and channels), 5 (objects), 6 (enforcement for object stores), 7 (polish). Each phase epic goes: plan and task beads, then **owner go-ahead**, then the build tasks, then the gate that all unit, integration and e2e tests pass, then a subtitled demo video, then the **owner's final review**. The next phase's plan waits for that review.
- **Human gates.** A bead labelled `human-gate` belongs to the owner. Never close it yourself or treat it as work. When one is ready, ask the owner (numbered plain-text questions in chat, never the AskUserQuestion tool), record their answers in its notes, and wait for their explicit go-ahead.
- **Spikes and results:** `ai/spikes/README.md`. **Plans:** `ai/plans/phase-<n>.md`. **Demo videos:** `ai/demos/phase-<n>/`.
- Local clusters: follow the host `kind` skill. Name them `kagent-collab-<name>` and always pass `--context`. The Anthropic key is `~/.secrets/claude-api-key`; never print it.
- **A fresh cluster for every phase.** Each phase starts on a new cluster `kagent-collab-p<n>` (for example `kagent-collab-p0` for phase 0 (foundations)), built from scratch with the procedure in `ai/deployment-spec.md`, never by patching an older cluster. Run the earlier phases' e2e acceptance tests on it before building anything new. This proves the stack rebuilds cleanly. Once the new cluster passes those tests, delete the previous phase's cluster. Anything applied by hand must go into the deployment procedure, or the rebuild will miss it.

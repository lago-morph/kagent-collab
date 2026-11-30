# Spec: `moe-spec-review`

- **ID**: SKILL-SPEC-6cb4b09af3
- **Source retrospective**: ../2026-11-30-2.md

## Intent

Run a mixture-of-experts review of a design spec: independent role reviews grounded in reference source, followed by topic-owner consensus rounds in which the reviewers message each other directly. It ends in one summary report and a menu of concrete questions for the owner.

It ran once in this session (9 roles, 9 topics) and produced findings the owner acted on. But it needed hand-made roster, brief and round-2 files, and it bottlenecked on the one reviewer who sat in seven topics.

## Trigger

- **Direct:** "mixture of experts review", "have N experts review the spec", "review with these roles and reach consensus".
- **Negative:** a single-reviewer code review (use `code-review`), or a request to edit the spec directly.

## Inputs

- The spec path.
- The role list, each with a lens paragraph.
- Read-only reference sources to clone (the exact tags or commits).
- The parent epic for beads.
- Owner constraints already known: read `owner-decisions.md` if it exists, and pass it to every reviewer.

## Outputs

- `ai/reviews/<role>.md`, one per role.
- `ai/reviews/consensus/T<n>.md`, one per topic.
- `ai/reviews/<spec>-moe-review.md`, the summary.
- Beads:
  - one per role and one per topic;
  - a consensus bead that depends on all the role beads;
  - a deliverable bead that depends on the consensus bead;
  - a follow-up revision bead.

## Workflow

1. Create the epic, the role beads, the consensus bead and the deliverable, with dependencies.
2. Clone the reference sources read-only into `/tmp/ref/`.
3. Write a common brief (`/tmp/ref/BRIEF.md`) with:
   - the paths;
   - "verify claims in source, cite paths";
   - "gaps are valid findings, write question menus";
   - the file structure;
   - **"do not propose capabilities beyond the stated scope; mark speculative ideas as such"**;
   - the owner's known constraints.
4. Spawn every role in one message, in the background. After they're spawned, write `ROSTER.md` mapping role to agentId.
5. As each review lands, close its bead.
6. Round 2. Write `ROUND2.md`:
   - topics with one owner each;
   - **at most 3 participant seats per agent** (assign deputies otherwise);
   - "send, then end your turn; replies resume you";
   - at most two exchange rounds;
   - "proceed without a silent participant and note it".
7. When every topic file exists, write the summary:
   - a verdict;
   - headline changes;
   - verified factual corrections;
   - open questions answered from source;
   - must-fix items by topic;
   - a decisions table.
8. **Present the decisions as numbered plain-text questions in chat**, never the AskUserQuestion tool. Record the answers in the revision bead and in `owner-decisions.md`.

## Concrete examples

### Example 1: kagent-collab spec v0.2

Nine roles, with kagent v1.0.1 and Substrate v1.0.0 cloned into `/tmp/ref`. Round 1 found the 8083 port, the insecure-mode bypass, the missing curl and `ResolveAgentIdentity`. In round 2, T1–T9 converged. The kagent reviewer's seven seats delayed T1, T3 and T7. Outputs are in `ai/reviews/`, committed as `a4d4d38`.

### Example 2: what to avoid next time

Reviewers proposed an AgentAccessPolicy CRD, chaos tests, 24 h soaks and audit mode, and the owner discarded all of them. With the scope line in the brief and the owner constraints passed in, the menu would have been about half its 56 must-fix items.

## Anti-patterns

- **Pointing the owner at the report.** The owner said "I don't want to go read that file". Ask the questions.
- **One agent in seven topics.** It became the bottleneck.
- **Treating timeout constants as latencies.** The 2-minute create was a ceiling.

## Acceptance criteria

- [ ] Every role and topic has a bead, closed with its file path.
- [ ] No agent holds more than 3 participant seats.
- [ ] Each topic file has a resolution, dissent and a menu table.
- [ ] Owner questions are asked in chat as numbered text, and the answers are recorded.

## Files this skill creates / modifies

- `ai/reviews/*.md`, `ai/reviews/consensus/T*.md`: reviews and consensus.
- `/tmp/ref/{BRIEF,ROSTER,ROUND2}.md`: coordination (scratch).
- `ai/owner-decisions.md`: answers (created if absent).

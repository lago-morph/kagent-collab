# Spec: `kagent-spike-run`

- **ID**: SKILL-SPEC-9a0a3e1f89
- **Source retrospective**: ../2026-11-30-2.md

## Intent

Run one platform spike on a local kagent kind cluster the way this repo needs it:
- a bead is created and claimed first;
- the measurement uses real sessions over A2A, with the right headers;
- secrets and signed URLs are never printed;
- the result goes into the bead's notes and a row in `ai/spikes/README.md`, appended without destroying other rows;
- any doc consequence becomes its own doc-fix bead.

In this session about twenty such spikes ran by hand, and the same mistakes recurred: missing beads, a forgotten `A2A-Version` header, killed port-forwards, and a sed delete that dropped eight result rows.

## Trigger

- **Direct:** "spike X", "measure X on the cluster", "test whether kagent does X", "redo the tests with harness Y".
- **Proactive:** a doc states a platform behaviour that nobody has measured (a phase-0 spike list, an "open question" bead), and the cluster exists.
- **Negative:** pure source reading with no cluster interaction. Don't use it for building product code.

## Inputs

- A spike question and an objective sentence.
- The parent epic: the current phase epic, or the phase-0 spike epic for platform questions.
- The cluster name `kagent-collab-<name>`, created via the host `kind` skill; context `kind-<cluster>`.
- `~/.secrets/claude-api-key`, read only into Secrets or `--set-file` and never printed.

## Outputs

- One bead, closed, with its notes in the form:
  - `Objective:`
  - `Result: PASS|PARTIAL|FAIL|SUPERSEDED`
  - bullets with the numbers and the exact error strings
  - `Evidence:`
- One appended row in `ai/spikes/README.md`, with the row count checked to grow.
- Zero or more `Doc fix:` beads under the same epic, for docs the result contradicts.
- Scratch files only under `/tmp/spike/`, at mode 600 when they hold tokens or URLs.

## Workflow

1. `bd create "Spike: <question>" -t task -p 1 --parent <epic> -d "Objective: …"`, then `bd update <id> --claim`.
2. Make sure the port-forwards are up with the keep-alive loop `/tmp/spike/pf.sh <ns> <svc> <ports>`. Never `pkill -f` a pattern that the current command contains; kill by PID.
3. Make sure the agent you need exists. Recreate the Agent whenever controller config such as telemetry changes, so the golden snapshot is rebuilt. Wait for `condition=Ready`.
4. Drive the spike with `/tmp/spike/run.sh <agent> <msg.json>`. It sends `SendMessage` with `A2A-Version: 1.0`, the auth header from a file (`-H @demohdr`) and `returnImmediately`. It polls `GetTask` until the task reaches a terminal state, and prints the state, the elapsed time, the artifact and part shape, and the reply text with `X-Amz-*` masked.
5. For shell-level checks inside a session, send "Run this shell command exactly … report its full output verbatim". Build the command in Python from files, so signed URLs never appear in tool output.
6. Use FQDNs (`<svc>.<ns>.svc.cluster.local`) for every in-session endpoint. Serve presigned hosts on the default port.
7. Append the README row with a Python edit that inserts before a known anchor. Then assert that `grep -c '^| '` grew by exactly the number of rows added. Never use sed range deletes on that file.
8. `bd update <id> --notes "<Objective / Result / bullets / Evidence>"`, then `bd close <id> --reason "<one line with the numbers>"`.
9. For every doc statement the result contradicts, create a `Doc fix:` bead with the file, the statement and the measured fact. Fix it now or delegate it.
10. Commit `ai/spikes/` and push.

## Concrete examples

### Example 1: in-session RustFS download

Bead "Spike: in-session presigned RustFS download through egress".
1. Presign with boto3 in a pod.
2. A Haiku session runs `wget -q -O /tmp/hello.txt '<url>'`.
3. The first result was "bad address rustfs.ate-system.svc", so the endpoint became the FQDN.
4. The second result was 403. The egress log showed `http.host=rustfs.ate-system.svc.cluster.local` without `:9000`, so we added Service `collab-rustfs:80`.
5. The third result passed.

Outputs: the README row, the notes, and doc-fix bead kc-1jk.21.

### Example 2: harness swap re-run

Beads kc-1jk.32–.37 re-ran turn latency, reply shape, image tools, claim checks, JWT, traces and load on `kagent-default`. `run.sh` gave the shape `artifacts 1 parts [1]` against `[37]` on the Claude harness. The results went into notes plus a comparison table in the README, and an implementation bead links to them with `discovered-from`.

## Anti-patterns

- **Spikes without beads.** About ten ran before the owner noticed; a subagent had to backfill them.
- **`sed '/^## X/,$d'` on a results file.** It deleted every row appended below that heading.
- **`helm upgrade --reuse-values` without `--set-file providers.anthropic.apiKey=…`.** It resets the key Secret.
- **Printing logs that carry bearer tokens.** The classifier blocked it, rightly. Decode claims in a script instead.
- **Short Service names in session URLs.** Export fails silently.

## Acceptance criteria

- [ ] Every spike run creates or claims a bead before the first cluster command.
- [ ] The README row count never decreases across a spike commit.
- [ ] No token, key or `X-Amz-Signature` value appears in tool output or bead text.
- [ ] Each closed spike bead's notes start with `Objective:` and contain `Result:` and `Evidence:`.
- [ ] Contradicted doc statements each get a `Doc fix:` bead.

## Files this skill creates / modifies

- `ai/spikes/README.md`: appended result rows.
- `/tmp/spike/run.sh`, `/tmp/spike/pf.sh`: helper scripts (scratch; not committed).
- Beads under the phase epic: the spike bead plus any doc-fix beads.

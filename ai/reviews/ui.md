# UI designer review of spec v0.2

## Verdict

I would not build the live view from this spec. §12.2 is two bullets and a diagram placeholder, and it is the part the audience actually looks at. The backend contracts (§7, §8) are buildable, but the spec says nothing about what agent collaboration looks like inside the kagent UI. Untouched, the proxy's messages will show up there as confusingly labelled "You" bubbles with identical titles. Confidence in the rest of the spec, from a UI angle: medium-high. Confidence that the demo will "blend in and look cool" as written: low.

## Strengths

- The proxy is the single point that sees every decision, so one event stream (§12.1) can drive both the view and the e2e assertions. That is the right source of truth.
- Events never carry payloads (§12.1), so a projected screen cannot leak model content or object bytes.
- Every decision carries `rule` and `mode` (§12.1, §4.2). That is exactly what a "why was this allowed or denied" affordance needs.
- `/v1/state` exists as a snapshot-then-stream pattern, which is how a late joiner gets a correct picture.
- §14.6 already names the right extension surfaces (route, nav item, `chatPartRenderers`, rail markers), so the gap is acknowledged.

## Findings

1. **[blocker] The live view has no design.** — §12.2, §11.8.
   - Problem: §12.2 is "sessions as nodes grouped under their Agent; an edge flashes per event, coloured by kind" plus a denials list. It leaves out all of these:
     - layout algorithm and node shapes
     - colour assignments and legend
     - inspector, timeline and empty states
     - reconnect and theme behaviour
     - how many nodes before collapsing
     - deep links
   - The phase 7 check ("shows every event type") can be met by a JSON dump.
   - Suggestion: adopt the concrete proposal in the "UI proposal" section below, or something like it, as §12.2 to §12.6, and replace the check with the acceptance checks listed there.

2. **[major] kagent's UI stack is Vite + React 19 + antd 6 + Emotion, not Next/shadcn/Tailwind. The live view must use the same stack to blend in.** — §12.2.
   - Evidence: `ui/AGENTS.md` ("Vite + React 19, TypeScript, antd 6 for components, Emotion for styling … SWR for reads"). `ui/package.json` has antd ^6.6.8, @emotion/react, lucide-react, swr, chart.js, mermaid and react-router-dom 7.
   - It ships as a static nginx bundle with runtime settings in `window.environmentVariables` (`ui/Dockerfile`, `ui/entrypoint/main.go`).
   - Design tokens live in `ui/src/theme/theme.ts`, with dark and light palettes:
     - dark: `bg #08070c`, `bgElevated #17151d`, `border #322c3d`, `primary #6d28d9`, `primaryText #a78bfa`
     - pill triples for success, warning, danger, info and accent
     - radius 8/10/12, a 4px spacing scale, system font stack, header 56px, sidebar 240/68px
   - Suggestion: the spec should say the live view is React 19 + antd 6 + Emotion + lucide-react, with kagent's `theme.ts` copied verbatim (pinned to 558e3d7) for standalone use.

3. **[major] Proxy-created sessions will be unreadable in the kagent UI rail: every title is the envelope.** — §5.3, §11.2 check 2, open question 10.
   - Problem: the rail titles an unnamed conversation from its first message. It joins the text parts with no separator (`messageText`, `ui/src/components/chat/messageText.ts`) and cuts at 60 characters (`AUTO_TITLE_LENGTH`, `autoTitleFrom` in `ui/src/components/agent-instances/instanceLabels.ts`; used by `ui/src/api/hooks/useConversationTitles.ts`).
   - So every reviewer session opened by one orchestrator session gets the same title, roughly `[collab] from agent kagent/pr-orchestrator (session 0f3c…) on…`. A rail of six such rows is useless, and so is a click-through from the graph.
   - Suggestion: right after creating a session, the proxy calls `SessionService.UpdateSessionName` as the owner. That RPC exists in `proto/kagent/api/v1/sessions.proto`, and the UI uses it as `agentInstances.rename` in `ui/src/api/grpc/operations.ts`.
   - Name format: `⇠ pr-orchestrator · <first line of message, ≤60>` for A2A, and `⇠ #alerts 1–3` for notify. 200 runes maximum.
   - Add a phase 1 check that it happened, and make the name a pure function so the tests can assert it.

4. **[major] The `[collab]` envelope renders as the human's own purple bubble, labelled "You".** — §5.3, §14.6 "kagent UI extension".
   - Problem: the envelope sits in a user-role message. The default renderer draws a right-aligned `primary` bubble with the plain text (`TextPart` in `ui/src/components/chat/ChatMessageItem.tsx`) under a header that says "You" (same file, `isUser ? "You" : "Agent"`).
   - For an audience this reads as "the presenter typed this", which is the opposite of the pitch.
   - A `chatPartRenderers.text` override can redraw the envelope part as a caller card. It cannot change:
     - the "You" header label, which is outside the part
     - the right alignment (`justifyItems` is set from the role)
     - the visible metadata: renderer props are only `part, role, messageId, taskId, sessionId` (`ChatPartRendererProps`, `ui/src/appExtensions/types.ts`), and `ChatTextPart` carries no metadata (`ui/src/api/chat/types.ts`). So the renderer has to parse the text line, not `collab.kagent.dev/caller`.
   - Suggestion: make the envelope text machine-parseable on purpose and define its grammar. An example: `[collab] from agent kagent/pr-orchestrator · session 0f3c1a2b-… · for admin@kagent.dev`, with the full UUID, because deep links need it.
   - Record that "You" stays the label unless kagent upstream adds a role-label point.

5. **[major] `chatPartRenderers` replace whole renderers, and the core ones are not exported.** — §14.6.
   - Problem: "The replacement owns the part completely" (`ui/docs/app-extensions.md`, "Chat message parts"). `TextPart` is module-private and `ToolCallCard` is not in the barrel (`ui/src/appExtensions/index.ts`).
   - An extension that wants to decorate only collab text and tool parts has to re-implement the core bubble and the tool card for every other part. That means importing `@/components/chat/MarkdownMessage` and `ToolCallCard` from outside the barrel, which works because the build is in-tree, but drifts.
   - Suggestion: accept the copy for the prototype (about 60 lines) and list "pass the core renderer as `Default` in `ChatPartRendererProps`" as an upstream ask in §0.3 or §14.4.

6. **[major] A collab denial in chat looks like a crash.** — §8.1, §11.5.
   - Problem: a `permission_denied` tool result has `isError: true`. `ToolCallCard` then paints a `danger` border and a red "failed" tag (`ui/src/components/chat/ToolCallCard.tsx`, `describe()`).
   - On the demo's star moment, "the denied write", the chat shows a generic failure with raw JSON.
   - Suggestion: a `tool_result` renderer that recognises collab tool names and draws `permission_denied` as a calm "Blocked by policy" record. Details are in the proposal under "In-chat renderers".

7. **[major] The standalone page against an extension: the spec picks the page without weighing the trade-off.** — §12.2 ("No kagent UI rebuild"), §14.6.
   - Facts:
     - Extensions are build-time only ("No runtime installation … installing one is an edit and a rebuild", `ui/docs/app-extensions.md`, "Deliberate limitations").
     - An install is two lines in `ui/src/appExtensions/activeExtensions.ts`.
     - Deploying it means building the UI image (`make build-ui`, `ui/Dockerfile`) and overriding `ui.image.*` in the chart (`helm/kagent/values.yaml`).
     - Runtime settings go through `ui.env` with names prefixed `KAGENT_UI_EXTENSION_` (`vite.config.ts` `EXTENSION_ENV_PREFIX`; `values.yaml` `ui.env`).
     - nginx has no hook for an extra `location`, because `files/nginx.conf` is chart-templated. So the extension must call the proxy cross-origin and the proxy needs CORS.
   - Suggestion: build the live view **once** as a component package, and mount it two ways:
     - Phase 7a: the proxy embeds it at `/ui`, with no kagent change, used by e2e.
     - Phase 7b: an `AppExtensionConfig` that mounts the same component on route `/collab`, plus chat renderers, rail markers and a dashboard card.
   - Ratify 7b as "prototype, optional" rather than "deferred". The chat renderers (findings 4 and 6) are where blending in matters most, and only an extension can provide them.
   - State the rule that the extension is a UI fork of two lines plus a package, not a core change, so the "no kagent core changes" goal still holds.

8. **[major] The event schema cannot draw the graph or deep-link as specified.** — §12.1.
   - The example truncates `session: "0f3c…"`. Event fields must carry full UUIDs, because the kagent chat URL is `/agents/:id/chat` with `:id` the conversation UUID (`ui/src/router/routes.ts` `agentChat`; `ChatConversationRef.id` is "The Session UUID, also its A2A conversation ID", `ui/src/api/chat/types.ts`).
   - Required additions (proposed shape in Q3):
     - On every subject: `root_session` and `depth`, so the view can group by run and lay out by depth.
     - On `a2a.*`: `target_session`, `task_id` and `state`. On `a2a.reply`: the terminal state.
     - On `channel.notify`: the created session and `from_seq`/`to_seq`.
     - On `deny`: `code` (permission_denied or unauthenticated), `attempted` (for example `memory.put`), `message`, and for permission_denied the object's rule count.
     - On `quota`: `limit` and `current`/`max`.
     - On `policy_changed`: the object, generation and a before/after rule summary.
     - On `channel.read`: `count`. Empty long-poll reads must not animate.

9. **[major] SSE framing, resume and auth are unspecified, and `EventSource` cannot send an Authorization header.** — §7.6, §9.5.
   - Suggestion:
     - Set `id: <seq>` on every SSE event and honour `Last-Event-ID` and `?since=`.
     - If the requested seq is older than the ring buffer, send `event: reset` and the client refetches `/v1/state`.
     - Send a heartbeat comment every 15 s so a dead `kubectl port-forward` is detected.
     - Auth: for the standalone page, `/ui/?token=…` sets an HttpOnly SameSite=Strict cookie and redirects to strip the token from the URL. For the extension, fetch-based SSE with `Authorization: Bearer`, plus a CORS allow-list (`viewer.allowedOrigins`).
     - Put a `boot_id` in `/v1/state` and on every event, so a proxy restart (ring buffer lost, seq reset) is detected rather than misread as "no new events".

10. **[major] `/v1/state` has no schema.** — §7.6 ("resources, cursors, recent sessions, provenance, invalid policies").
    - The view's whole first paint, including the empty state, comes from it. Proposed shape in Q3.

11. **[minor] Colour by primitive alone fails colour-vision checks, and kagent already measured this.** — §12.2 ("coloured by kind").
    - Evidence: `ui/src/components/dashboard/chartTheme.ts` records that violet against blue measures ΔE 1.9 under protanopia. kagent ships a single-hue chart palette because of that. It also measures every token pairing for contrast (comments throughout `theme.ts`).
    - Suggestion: give every primitive a distinct node shape, edge dash pattern and lucide icon as well as a hue. Validate the four hues on `bgElevated` in both modes, as kagent's own validation does.

12. **[minor] The view arrives in phase 7, but every earlier demo depends on it.** — §11, §12.3 ("Earlier phases demo the same steps without the page, using … `/v1/events`").
    - A raw SSE stream is not a demo.
    - Suggestion: ship the activity feed and the A2A graph in phase 1, since the event stream exists from phase 0. Then add a node kind per phase. Phase 7 becomes polish: timeline, replay and the extension.

13. **[minor] "Denials flash red" is alarming and implies something broke.** — §12.2.
    - In this demo a denial means the system works. See "Denials" in the proposal. Also, permission_denied (policy did its job) and unauthenticated (something is wrong) need different tones.

14. **[minor] Vocabulary.** — throughout.
    - kagent's UI says "conversation" and shows IDs as the first 8 hex characters (`shortInstanceId`, `instanceLabels.ts`; the rail fallback is `Untitled · 50b46891`). The view should say "conversation (session)" once in the legend, then use the same 8-character short IDs so a node and a rail row can be matched by eye.

15. **[minor, outside lens] Open question 6 is probably already answered.** — §13 open question 6.
    - The UI source states a "one-turn-per-instance rule the controller enforces": a second message while a turn is active is refused with `FailedPrecondition` (`ui/src/api/chat/types.ts`, the `SendMessageInput.taskId` and `ChatHistory` comments).
    - The kagent expert should confirm. If so, map the refusal to `target_unavailable` now and say so in the `a2a_send` description.

---

## UI proposal

### Where it lives

| Surface | What | Phase | kagent change |
| --- | --- | --- | --- |
| Proxy rename on create | `UpdateSessionName` (finding 3) | 1 | none |
| `/ui` on proxy | Live view, standalone (React app embedded with `go:embed`) | 1 (feed + A2A graph), grows per phase | none |
| kagent UI extension `collab` | Route `/collab` (same LiveView), nav item, chat renderers, rail marker, gutter action, dashboard card, agent badge | 7b | UI image built from a 2-line fork |

Nav item: order 250 ("between Agents (200) and Models (300)"; in core, Schedules sits at 275, `ui/src/components/Structure/navItems.ts`). Label "Collaboration", lucide `Network` icon. It renders antd `Menu` as the docs instruct.

Extension slots used (all exist in `ui/src/appExtensions/extensionPoints.ts`):
- `app_agents_agentRail_chatRow_marker`: a small `⇠` glyph and tooltip "Opened by pr-orchestrator · 0f3c1a2b" on proxy-created rows. It looks up the `instanceId` in `/v1/state`.
- `app_agents_agentRail_gutter_actions`: "Show in collaboration graph", which deep-links to `/collab?focus=<sessionId>`.
- `app_dashboard_dashboardOverview_summaryGrid_leadingCard`: a "Collaboration" stat card showing sessions, events and denials in the last hour.
- `app_agents_agentsList_agentListItem_badge`: a quiet `accent` pill "collab" on Agents carrying `collab.kagent.dev/access`.

### Main screen (`/ui` standalone, or `/collab` inside the kagent shell)

```
┌─ 56px header, bgElevated ──────────────────────────────────────────────────────────────┐
│ ◆ kagent  Collaboration   Run ▾ [PR review · pr-orchestrator · 17:04]   ● Live          │
│   enforced: [a2a][memory][channel][blob]  (open mode → amber "Open: not enforced" pill) ☾ │
├──────────────────────────────────────────────────────────────┬─────────────────────────┤
│  AGENTS & CONVERSATIONS                      SHARED STATE     │ ACTIVITY        360px   │
│                                                               │ [All][Denied 2][A2A]    │
│  depth 0          depth 1                                     │ [Chan][Mem][Obj]        │
│ ┌pr-orchestrator┐ ┌pr-reviewer ─────────┐   ┌───────────────┐ │ ─────────────────────── │
│ │ ◉ 0f3c1a2b    │━▶│ ◉ 7a21c0de working │──▶│▣ review-gotchas│ │ 17:04:11 ⛨ Blocked     │
│ │  "Review #42" │━▶│ ✓ 9b02ffe1 done    │◀┄┄│  memory · 3 keys│ │ pr-reviewer → write    │
│ └───────────────┘ └────────────────────┘   │▤ repo-seeds    │ │ review-gotchas  ×2      │
│                                             │  blob · v3      │ │ 17:04:09 ⇢ a2a.send …  │
│ ┌alert-source┐   ┌diag-triage┐ ┌diag-k8s┐  │≋ alerts  seq 14 │ │ 17:04:02 ▤ fetch v3 …  │
│ │ ◯ 33ab…    │   │ ◉ c1d2…   │━▶│ ✓ …    │  │  ▮▮▮▮▮▯ lag 1  │ │                         │
│ └────────────┘   └───────────┘ └────────┘  └───────────────┘ │                         │
│  ▸ Legend                           [policy overlay ◻] ⤢ fit ▫▫│  (antd List, virtual)   │
├──────────────────────────────────────────────────────────────┴─────────────────────────┤
│ TIMELINE 17:02 ┤··•·•··••·✕·····•·•▲····•··├ 17:09   ◀ Replay ×4 ▶   ● Live  ⏸ Pause    │
└────────────────────────────────────────────────────────────────────────────────────────┘
```

Inspector: an antd `Drawer` on the right, over the activity panel, opened by clicking a node.
- **Conversation:**
  - agent, owner, state, created time, depth and root
  - provenance breadcrumb (`human → pr-orchestrator 0f3c → pr-reviewer 7a21`)
  - counts per primitive
  - **Open in kagent ↗** (`{kagentUIURL}/agents/{uuid}/chat`)
  - **Agent ↗** (`/agents/{ns}/{name}`)
- **Memory:** keys with version and `updated_by`. No values: the event and state contracts forbid them, which is right on a projector.
- **Channel:** head seq, retention window, one cursor bar per subscriber (committed against head, so lag is visible), notify entries with the debounce countdown.
- **Blob:** versions with sha256 (first 8), size, publisher.
- **All resources:** the object's `access` rules as a small antd `Table` (verbs × subjects). The row of the rule that allowed the last decision is highlighted, and there is a "Check access" form backed by `/v1/can-i`.

### Layout algorithm (deterministic, not force-directed)

Physics layouts jitter as nodes arrive, which on a live screen reads as chaos. Use fixed lanes:

- **Columns = Agents**, ordered by the minimum provenance depth of their conversations, then by first-seen time. Channels that notify sit in a narrow column left of the agent they wake.
- **Inside an Agent column:** a group node (antd card look, `surfaceCard` gradient, `radius.lg`) holds conversation chips stacked top to bottom by `created_at`. A new chip appends, so nothing already on screen moves.
- **Shared state:** a fixed right-hand column. Channels on top, then memories, then blobs, each sorted by name. This column is drawn from `/v1/state` before any event, so the screen is never empty.
- **Edge routing:** smooth-step edges from React Flow. A2A edges run left to right between conversation chips. Resource edges run from chip to the right column.
- **Run focus:** the Run picker lists root conversations (depth 0, plus notify roots). Focusing a run dims everything outside it to 25% opacity. "All runs" shows the union.
- **Density rules:**
  - More than 6 chips in one Agent column for the focused run: the column collapses to the 5 most recent plus a stack chip "+14 more", whose aggregated edges show count badges. Clicking the stack expands it.
  - Conversations idle for more than 10 minutes fade to 50% and drop out of "Live" focus.
  - Sizing: at the loop-guard worst case (20 sessions per root, depth 4), the focused view is at most about 5 columns × 6 chips plus the resources, roughly 40 nodes. That is the readable ceiling on a 1080p projector at a 14 px label size.
- Edges are aggregated per (source, target, primitive, verb) with a count. An individual event is a particle, not a new edge.

### Visual language (derived from kagent tokens, `ui/src/theme/theme.ts`)

| Element | Shape | Edge | Hue (dark / light) | Icon (lucide) |
| --- | --- | --- | --- | --- |
| Conversation | pill chip, 28 px, `bgElevated`, `border` | — | state ring: working = `primaryText` pulse, done = `successText` ✓, failed = `dangerText`, suspended = `textMuted` | `MessageSquare` |
| Agent group | card, `surfaceCard`, `radius.lg` | — | header text `text`, namespace `textMuted` | `Bot` (as in the nav) |
| A2A | — | solid, arrowhead, 2 px | `primaryText` `#a78bfa` / `#6d28d9` (brand: agents talking is the hero) | `ArrowRightLeft` |
| Channel | stadium "pipe" with seq ticks | dotted 2-4 | `infoText` `#93c5fd` / `#1d4ed8` | `Radio` |
| Memory | rounded square | long-dash | new token, teal, about `#5eead4` / `#0f766e` (validate) | `Database` |
| Blob | box with folded corner | solid, 3 px | new token, orange, about `#fdba74` / `#c2410c` (validate) | `Package` |
| Notify | — | dotted, channel → new chip | `infoText` | `BellRing` |
| Denied | shield "gate" on the target boundary | dashed, ends short | `dangerBorder` and `dangerBg` pill (quiet, not filled) | `ShieldX` |
| Quota | gauge badge on the chip | — | `warningBorder` / `warningText` | `Gauge` |
| Open-mode allow | no decoration | — | — | — |
| Policy-enforced allow | tiny shield tick on the hover card only | — | `textMuted` | `ShieldCheck` (the Policies nav icon) |

Rules:
- Red and amber are reserved for denials and quotas, and green only for completed state. Primitives never use status hues.
- Every primitive differs by shape, dash and icon as well as hue (finding 11). Run kagent's dataviz/CVD validation on the four hues against `bgElevated` in both modes before fixing the values.
- Background: the kagent shell's radial `primary` wash (`ui/src/components/Structure/AppLayout.tsx`). The standalone page copies it so the two look the same side by side.
- Typography: `font.body` throughout, `font.mono` for IDs, seqs and versions. Labels are at least 13 px, 14 px in presenter mode.
- Both themes come from `themeFor(mode)`. The standalone page honours `prefers-color-scheme` and a toggle. Light mode matters on bright conference projectors.

**Motion:**
- A particle (6 px dot in the edge hue) travels the edge in 600 ms, in the direction data flows:
  - send, publish, write, upload: from the actor
  - read, fetch, reply: to the actor
- The edge glows to full opacity, then settles to 35% over 1.5 s.
- At most 4 particles per second per edge. Bursts coalesce into a "×N" pulse. A `channel.read` with `count: 0` never animates.
- `prefers-reduced-motion` turns particles into an opacity step.
- New chips fade and slide in over 200 ms. Nothing else moves.

### Denials: satisfying, not alarming

- **Copy:** call it "Blocked by policy", not "Error". The framing is that the guard held.
- **On the graph:** the attempted edge draws dashed and the particle travels about 85% of the way. At the target it stops against a small `ShieldX` gate that pulses once (scale 1 → 1.15 → 1, 300 ms) in the `dangerBorder` hue. The gate stays visible for 10 s, then shrinks to a count badge on the edge.
- **No:** full-screen flash, shake, sound or saturated fill.
- **In the panel:** each denial is an antd `Alert`-sized card in the danger pill triple (`dangerBg`/`dangerBorder`/`dangerText`, the same quiet pill shape kagent uses for statuses):

  > ⛨ **Blocked by policy** · 17:04:11
  > `pr-reviewer` (7a21c0de) tried **write** on AgentMemory `review-gotchas`
  > No rule on this object grants `write` to Agent `kagent/pr-reviewer`. [Show rules] [Open conversation ↗]

  - Identical subject/object/verb denials collapse into one card with "×N".
- **Tones:** `unauthenticated` uses a stronger tone (danger border with "Identity rejected"), because that one is a real anomaly. `quota` uses the warning triple ("Loop guard: depth 5 > max 4").
- **Rule flip (demo step 3):** a `policy_changed` event outlines the resource node in `accentBorder` for 2 s with the tag "rules changed (gen 7)". With the policy overlay on, the "may write" dotted line from `bug-analyst` visibly disappears or appears. The next denial lands right after, which is the payoff shot.

### Policy overlay (toggle)

When the toggle is on, `/v1/state`'s parsed rules draw as faint dotted "may" edges (subject Agent → object) labelled with verbs, and label selectors are shown as a chip `team=diag`. This turns demo step 1 ("show the access rules") into something visual rather than a YAML scroll. It needs `/v1/state` to include parsed rules per object and the subjects resolved against Agents.

### Timeline and replay (late joiners)

- **Bottom strip:**
  - Events as ticks on a time axis, coloured by primitive. Denials are drawn as `✕` above the axis and policy changes as `▲`.
  - Runs are shown as faint bands spanning first to last event of each root.
  - Brushing a range filters the activity list.
- **Replay ×1, ×4 or ×16:** the graph resets to the state at the start of the selected run and re-applies events from the ring buffer. The header pill becomes amber "Replay 17:04:11", per kagent's "say when data is not real" rule (`ui/AGENTS.md`). "● Live" jumps back.
- The 10,000-event ring buffer covers many runs. After a proxy restart the timeline starts at the restart, with a marker "proxy restarted 17:20, earlier history lost", detected from `boot_id`.
- **Exported fixture:** `GET /v1/events?format=jsonl` saves a run. The same JSONL drives the UI's mock mode, Playwright tests, and a backup demo if the cluster misbehaves on stage. It is labelled "Recorded" in the header.

### Empty, loading, error and reconnect states

| State | What the viewer sees |
| --- | --- |
| Loading `/v1/state` | antd `Skeleton` lanes, the same skeleton the rail uses |
| No events yet | Agents and resources from `/v1/state`, greyed, with a centred card "Waiting for the first collaboration. Start a chat with **pr-orchestrator** ↗" deep-linking to `{kagentUIURL}/agents/kagent/pr-orchestrator/new` (`paths.agentNewChat`) |
| No collab objects at all | "No AgentChannels, AgentMemories or AgentBlobs in this cluster", with the `kubectl apply` command to copy |
| Open mode (phases 1 to 3) | amber pill in the header "Open: policy not enforced for a2a · memory · channel" |
| SSE dropped | header pill amber "Reconnecting… (3)", with exponential backoff 1, 2, 4 and 8 s up to a 15 s cap. The graph stays but desaturates 20%. |
| Resume gap or `reset` | refetch `/v1/state`, then a toast (`react-hot-toast`, already a kagent dependency) "Caught up: 37 events while disconnected" |
| Proxy unreachable for more than 30 s | red pill "Offline — showing state as of 17:04:52" and a Retry button. Never silently stale. |
| Token missing or invalid (401) | full-page card "Viewer token required", showing the command to fetch it from Secret `kagent-collab-tokens` without echoing the value, plus an input to paste it |

### In-chat renderers (extension, phase 7b)

- **`text`:**
  - If `role === "user"` and the text matches the envelope grammar, render a caller card: `accent` pill triple, `Bot` icon (or `Radio` for a channel), "From **pr-orchestrator** · 0f3c1a2b · for admin@kagent.dev", with links to the caller's conversation and to the graph focused on this conversation.
  - Otherwise render the copied core `TextPart` (finding 5).
- **`tool_call` and `tool_result`:** match collab tools by name suffix. The regex `(^|[_.:])(a2a_send|a2a_get_task|…)$` covers harness prefixes; the exact prefix per harness is unverified (Q8).
  - `a2a_send` result: "Opened conversation with **pr-reviewer** 7a21c0de ↗ · working".
  - `memory_put`: "Wrote `auth/token-refresh` v17".
  - `object_fetch`: "Fetched `widgets` v3 · 48 MiB".
  - `permission_denied`: the "Blocked by policy" record (shield, danger pill, `message`, no raw JSON by default, "details" expander).
  - Any other tool falls back to a copy of `ToolCallCard`.

### Implementation recommendation

- **Package:** `ui/collab-live/` in this repo, using the same versions as kagent 1.0.1's `ui/package.json`: React 19, TypeScript, Vite 8, antd 6, @emotion/react (`jsxImportSource`), lucide-react, swr, date-fns, react-hot-toast.
  - Add one dependency: **@xyflow/react** (React Flow v12, MIT) for pan, zoom, minimap, custom nodes and edges, with the deterministic lane layout above written by hand (about 150 lines). No elkjs or dagre needed.
  - Do not use mermaid, which is static, or chart.js for the graph. chart.js is fine for the dashboard card sparkline.
  - Do not use Tailwind or shadcn: kagent does not.
- **Theme:** `theme/kagentTheme.ts`, a verbatim copy of kagent `ui/src/theme/theme.ts` at 558e3d7 with a header comment naming the source commit, plus 2 additional tokens (memory and blob hues).
  - Standalone mode wraps the app in antd `ConfigProvider theme={antdThemeFor(mode)}` and Emotion `ThemeProvider theme={themeFor(mode)}`.
  - Extension mode does neither and reads the host's theme, so an operator's theme override restyles the view too.
- **Structure:**
  - `LiveView` (pure; props `apiBase`, `auth`, `kagentLink`, `linkComponent`).
  - `useCollabStream` (state fetch, fetch-based SSE, `Last-Event-ID` resume, backoff).
  - `reduce(state, event)`: pure, and unit-tested with vitest against the JSONL fixtures recorded by the e2e driver.
  - `standalone/main.tsx`.
  - `extension/collabExtension.tsx`, exporting an `AppExtensionConfig` that reads `readEnv("KAGENT_UI_EXTENSION_COLLAB_URL")` and `readEnv("KAGENT_UI_EXTENSION_COLLAB_VIEWER_TOKEN")`.
  - Warning for the spec: that token is in `window.environmentVariables` and readable by anyone who can load the UI. That is fine for a read-only viewer in a demo.
- **Proxy:** embed `collab-live/dist` with `go:embed`, serve it at `/ui/` with an SPA fallback, a CSP of `default-src 'self'`, and the viewer cookie flow. Add config:
  - `viewer.kagentUIURL`: the base for deep links, set to whatever port-forward the demo uses.
  - `viewer.allowedOrigins`: CORS for the extension.
- **Extension build:** add a Makefile target that copies kagent `ui/` at v1.0.1, applies the 2-line `activeExtensions.ts` patch, adds `collab-live` as a workspace or path dependency, runs `docker build`, loads the image into kind and sets `ui.image.*` and `ui.env`. Keep it optional so a pinned stock UI still works.
- **Acceptance checks (replacing §11.8):**
  - With the recorded A and C fixtures, Playwright asserts:
    - node per conversation and resource, full UUID in its deep link
    - denial card text
    - timeline replay ends in the same graph as live
  - Screenshots in dark and light modes.
  - A 60-conversation fixture: no overlapping nodes, and the collapse stack appears.
  - Kill the SSE connection mid-run: the "Reconnecting" pill appears, then a catch-up toast, with no lost events.
  - Reduced motion: no particles.
  - Fail the test on console errors (kagent's own e2e habit, `ui/docs/app-extensions.md`, "Testing an extension").

## Gaps and question menu

1. **Where does the live view live: proxy page, kagent extension, or both?** Suggested answer: both, one component (finding 7). Phase 7a is the page and 7b the extension. Ratify 7b as "in prototype, optional", not "deferred".
2. **Which UI stack?** Suggested: kagent's own stack, React 19 + antd 6 + Emotion + lucide, plus @xyflow/react. Tokens copied from `ui/src/theme/theme.ts` at 558e3d7.
3. **What are the exact `/v1/state` and event schemas?** Suggested `/v1/state`:
   ```
   {boot_id, seq, mode:{enforce:[…]}, agents:[{ns,name,labels,access_rules,invalid}],
    resources:[{kind,ns,name,uid,description,access_rules,ready, kind-specific: head_seq|keys|versions}],
    sessions:[{id,agent,owner,created_at,root_session,depth,caller_session?,caller_channel?,state?}],
    cursors:[{channel,session,committed_seq}], edges:[{src,dst,primitive,verb,count,last_ts}],
    oldest_event_seq}
   ```
   Event additions are listed in finding 8.
4. **SSE framing, resume and restart detection?** Suggested: `id: seq`, `Last-Event-ID`, `reset`, a 15 s heartbeat, and `boot_id` (finding 9).
5. **How does a viewer authenticate?** Suggested: a cookie set from a `?token=` bootstrap for `/ui`, and a Bearer header with fetch-SSE plus CORS for the extension. State that the token is visible to UI users.
6. **How does a graph node map to a kagent conversation?** Suggested: `{kagentUIURL}/agents/{sessionUUID}/chat` and `/agents/{ns}/{name}`. Confirm in phase 0 that the actor UUID equals the instance ID (open question 5 territory).
7. **How do proxy-created sessions read in the rail?** Suggested: the proxy calls `UpdateSessionName` on create, using the name format in finding 3. Add a phase 1 check.
8. **What does the envelope look like to a parser and to a human?** Suggested: a fixed grammar with the full UUID, `·` separators and a single line. Record that the "You" label persists unless kagent upstream adds a hook.
9. **How are collab tool names spelled per harness in `tool_call.data.name`?** Add an open question 13: "record the tool name each harness reports for an MCP tool from RemoteMCPServer `collab`". Needed by the chat renderers.
10. **What is the graph's layout and density policy?** Suggested: deterministic lanes, run focus, a collapse beyond 6 chips per column, fade after 10 min idle (proposal).
11. **Which colours, shapes and icons per primitive?** Suggested: the table above. Validate the hues for CVD and contrast on `bgElevated` in both modes.
12. **What does a denial look like?** Suggested: "Blocked by policy" with a shield gate, the quiet danger pill and a collapsed ×N. A distinct tone for unauthenticated and for quota.
13. **What does a late joiner see?** Suggested: state snapshot, timeline with run bands, replay at ×1/×4/×16 labelled "Replay", and a JSONL export as a recorded backup demo.
14. **Empty, offline and open-mode states?** Suggested: the table above.
15. **Presenter needs?** Suggested:
    - presenter mode (`P` key): hides the activity panel and raises labels to 14 to 16 px
    - light mode for bright rooms
    - "fit to run" on run change
    - URL state (`?run=&focus=&theme=`) so a prepared tab opens exactly right
16. **When does the view appear?** Suggested: phase 1 (feed + A2A graph), growing per phase (finding 12).
17. **Is a policy overlay in scope?** Suggested: yes, cheap with rules in `/v1/state`, and it makes demo steps 1 and 3 visual.
18. **Does the view show memory values or channel payloads?** Suggested: no, ever. Keep §12.1's rule and show keys, versions and sizes only. State it as a UI rule too.

## Likely tensions with other roles

- **Architect / scope:** a UI package plus an optional extension build grows the prototype. My counter: one component, two mounts, and the phase 1 feed replaces the "raw `/v1/events`" demos the spec already plans.
- **kagent expert:** the 2-line fork of `activeExtensions.ts` and a custom UI image may read as touching kagent. It is the documented extension mechanism (`ui/docs/app-extensions.md`), not core. Upstream asks that fall out of this review:
  - a core-renderer fallback in `ChatPartRendererProps`
  - a role-label hook
  - an nginx `location` passthrough value
- **Infrastructure:** extension mode needs CORS on the proxy, a second port-forward or ingress, a custom UI image loaded into kind, and `ui.env` values. The standalone page needs `viewer.kagentUIURL` to match whatever port-forward is used.
- **Demo/sales:** we agree on the goal. They may want flashier denials (red flashes). I'd hold "satisfying, not alarming": a denial is the product working.
- **Tester:** recorded JSONL fixtures and Playwright replace a manual check. That needs the e2e driver to persist `/v1/events` per run, and it needs the event schema frozen early (finding 8).
- **Substrate / kagent experts:** confirm that the actor UUID equals the AgentInstance ID for deep links, and the one-active-turn rule (finding 15).
- **Security-minded reviewers:** a viewer token in `window.environmentVariables` is visible to every UI user, and the standalone cookie flow puts the token in a URL once. Acceptable for a read-only demo viewer; it should be stated.

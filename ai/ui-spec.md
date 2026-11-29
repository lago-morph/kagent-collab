# kagent-collab visualizer and demo controls (UI spec v0.3)

The visualizer is a single-page app served by the collab proxy at `/ui`. It does two jobs:

- **It shows** what the collaboration primitives are doing: sessions grouped by Agent, A2A messages and replies, channel deliveries, per-session queues, KV contents, loaded objects, review messages and policy denials.
- **It drives** the demo. Its buttons play the outside world: the webhook handler in the PR scenario and the alert sender in the incident scenario. It also has the reset and clear actions.

This file covers what the viewer sees and what each control does. The backend contract (endpoints, stream format, which telemetry query feeds which widget) is in `ai/architecture/ui.md` and `ai/architecture/observability.md`. Here, data is just "live data from telemetry and the proxy".

Source of truth: `ai/owner-decisions.md`. Items marked "(pending kc-…)" wait on a bead.

## 1. Ground rules

- **Stack:** kagent's own UI stack, at the versions in kagent v1.0.1 `ui/package.json`: Vite, React 19, TypeScript, antd 6, Emotion (`css` prop), lucide-react, SWR. One added dependency: `@xyflow/react` for the session graph. No Tailwind, no shadcn, no mermaid or chart.js for the graph.
- **Tokens:** a verbatim copy of kagent `ui/src/theme/theme.ts`, with a header comment naming the source version. The app wraps itself in antd `ConfigProvider theme={antdThemeFor(mode)}` and Emotion `ThemeProvider theme={themeFor(mode)}`. Components read colours, radii and fonts only from tokens.
- **Browser:** Chrome only. No colour-blind accommodation (owner decision), but meaning never depends on colour alone anyway, because every element also has a label or icon.
- **One shared view.** The demo-control state (which repo or responder maps to which session) lives in the proxy, not in the browser. A page reload, or a second viewer on another laptop, sees the same caches, sessions and history. Anyone with the page open can press the buttons. Nothing survives a proxy restart, and that is fine.
- **Say when data is not live.** Following kagent's `ui/AGENTS.md`, the page never shows stale or mocked data as if it were live (see section 7).
- **Not a security boundary.** The visualizer has no login of its own in this demo; access follows whatever fronts the proxy (open item for EC2, see owner decisions).

## 2. Layout

### 2.1 Shell (all screens)

```
+-- header 56px, bgElevated ---------------------------------------------------------------+
| [K] kagent-collab   [PR review] [Incident response] [System]     A2A:open KV:open Ch:open  |
|                                                       Obj:open   (*) Live   Grafana ->  (D)|
+-------------------------------------------------------------------------------------------+
|                                                                                           |
|                         scenario view (2.2 or 2.3), or System view (2.4)                  |
|                                                                                           |
+-- footer 28px, textMuted -----------------------------------------------------------------+
| proxy ok · controller ok · agentgateway ok · telemetry ok        phase 3 · build 1a2b3c4d |
+-------------------------------------------------------------------------------------------+
```

- **Tabs** (antd `Tabs`, selected tab in `primaryText`): "PR review", "Incident response", "System". The tab is in the URL (`/ui/pr`, `/ui/incident`, `/ui/system`) so a prepared browser tab opens on the right view. A tab for a scenario that the running phase does not support yet is hidden, not disabled.
- **Policy badges:** one quiet pill per primitive that exists in the current phase (A2A, KV, Channel, Object). `open` uses the warning pill triple with the text "open"; `enforce` uses the success triple with a `ShieldCheck` icon and the text "enforced". Read-only: the mode is set in configuration, not from the UI.
- **Connection pill:** "Live" (success), "Reconnecting…" (warning), "Offline" (danger). See section 7.
- **Grafana ->** opens the Grafana home of the otel-lgtm stack in a new tab.
- **Theme toggle** (sun/moon, lucide): dark is the default, light for bright rooms. The choice is kept in local storage.
- **Footer:** health of the four backends, the phase the proxy reports, and the proxy build. Each health item is a link to its Grafana logs.
- **Background:** the same radial `primary` wash the kagent shell paints (`ui/src/components/Structure/AppLayout.tsx`), so the two UIs look alike side by side.

### 2.2 PR review view

```
+-- CONTROLS ----------------------------------------------------------------------------+
| Webhook handler   [+ New PR on repo A]  [+ New PR on repo B]      [Forget sessions]    |
|                   [Clear KV store pr-tips]                                             |
+-- REPO -> SESSION CACHE --------+-- SESSIONS: pr-reviewer --------------------------------+
| repo A  ->  3f2a91c0  (2 PRs)   |  +- 3f2a91c0 "repo A" ------- working  queue 2 -+       |
| repo B  ->  (none yet)          |  | loaded: [repo-a-snapshot] [coding-standards] |       |
|                                 |  |         [repo-a-architecture]               |       |
|                                 |  | handling: PR #102   queued: #103, #104       |       |
|                                 |  +----------------------------------------------+       |
|                                 |  +- 9c0d77e1 "repo B" ------- idle     queue 0 -+       |
|                                 |  | loaded: [repo-b-snapshot] [coding-standards] |       |
|                                 |  +----------------------------------------------+       |
+-- KV: pr-tips ------------------+-- REVIEWS (scrolling, newest at bottom) ----------------+
| key                  value  by  |  17:04:11  repo A  PR #101  3f2a91c0                    |
| 3f2a91c0/status   reviewing #102|    Reviewed. Two findings: the retry loop in            |
| 3f2a91c0/tip-1    "check retry  |    client.go ignores context cancellation; ...         |
|                    backoff"     |    [trace ->]                                           |
| seed/tip-naming   "use ..." seed|  17:04:40  repo B  PR #201  9c0d77e1  ...               |
+---------------------------------+---------------------------------------------------------+
| ACTIVITY  [All] [A2A] [KV] [Objects] [Denied]                                             |
| 17:04:09  visualizer -> pr-reviewer 3f2a91c0   PR #103 on repo A   queued (2)   trace ->   |
| 17:04:02  pr-reviewer 3f2a91c0  object_fetch repo-a-architecture   claim check   trace ->  |
+-------------------------------------------------------------------------------------------+
```

- The **sessions panel** is one Agent group (the PR scenario has one Agent, `pr-reviewer`). Each session is a card with its short ID (first 8 characters of the UUID, as kagent shows IDs), its readable name, state, queue count, the PR it is handling, the PRs queued behind it, and its loaded-object boxes.
- The **reviews box** is an antd `List` that auto-scrolls to the newest entry unless the viewer has scrolled up; a "Jump to latest" chip appears then.
- The **activity strip** is the same component on every view (section 4.6).

### 2.3 Incident response view

```
+-- CONTROLS ----------------------------------------------------------------------------+
| Alert sender  [! Gateway API controller crashed]  [! 503s on the external load balancer]|
|               [Clear KV store incident-registry]                     [Forget sessions] |
+-- RESPONDER -> SESSION CACHE ---------------------------------------------------------+
| platform-incident-responder -> 5b1e02aa      edge-incident-responder -> (none yet)     |
+-- SESSION GRAPH (@xyflow/react) ------------------------------------+-- KV: incident-registry -+
|                                                                     | incident/inc-0001       |
|  platform-incident-responder      channel platform-incidents         |   active · gateway-api  |
|  +------------------+    ==publish==>  +-------------------------+   |   controller crashed    |
|  | 5b1e02aa working | ----deliver----> | kubernetes-specialist   |   |   by 5b1e02aa  17:03    |
|  | queue 0          | <---reply------- |   a0c4… idle  q0        |   | alert/503-ext-lb        |
|  +------------------+ ----deliver----> | infrastructure-specialist|  |   dependent on inc-0001 |
|                       <---reply------- |   77d9… working q1      |   |   by 8e3f…  17:05       |
|                       ----deliver----> | security-specialist     |   |                         |
|                                        |   c2e8… idle  q0        |   |                         |
|                                        +-------------------------+   |                         |
|  edge-incident-responder          channel edge-incidents             |                         |
|  +------------------+                  +-------------------------+   |                         |
|  | 8e3f… idle       |                  | infrastructure-specialist|  |                         |
|  +------------------+                  | security-specialist     |   |                         |
|                                        +-------------------------+   |                         |
+-------------------------------------------------------------------+---------------------------+
| ACTIVITY  [All] [A2A] [Channel] [KV] [Denied]                                             |
| 17:03:12 platform-incidents  publish -> 3 listeners  {"incident_type":"kubernetes",...}   |
| 17:03:40 infrastructure-specialist 77d9… -> platform-incident-responder 5b1e02aa  reply   |
+-------------------------------------------------------------------------------------------+
```

- **Rows are channel instances.** Each row has the writer (responder) session on the left and the channel's listener group on the right, labelled with the `Channel` name. A second channel instance of the same Channel (for example after "Forget sessions") gets its own row, newest at the bottom, and older rows fade to 50 %.
- The same specialist Agent appears in both rows as **separate sessions**, as the owner decisions require. Each listener card names the Agent and its session's short ID.
- **Edges:** publish (writer to channel box), delivery (channel box to each listener, drawn as a fan of short edges), reply (`a2a_send` from a specialist back to the responder session). See section 5 for shapes.

### 2.4 System view

The minimal phase-0 page, kept later as the place to check the setup before a demo:

```
+-- BACKENDS -----------------------------+-- AGENTS (kagent) --------------------------------+
| proxy          ok   build 1a2b3c4d      | kagent/pr-reviewer             3 sessions  ->    |
| controller     ok   kagent v1.0.1       | kagent/platform-incident-responder 1 session ->   |
| agentgateway   ok                       | ...                                               |
| telemetry      ok   last span 2 s ago   |                                                   |
+-- COLLAB OBJECTS -----------------------+-- RECENT TRACES (from telemetry) -----------------+
| KVStore pr-tips          enforce        | 17:04:11 a2a_send pr-reviewer ...   trace ->      |
| Channel platform-incidents open         | 17:04:02 object_fetch ...           trace ->      |
| ObjectStore pr-context   enforce        |                                                   |
+-----------------------------------------+---------------------------------------------------+
```

- Agents link to kagent's Agent page (`/agents/:namespace/:name`). Sessions link to the kagent chat (`/agents/:id/chat`, with the full session UUID).
- Collab objects show kind, name, policy mode and a "rules" popover listing the access rules (verbs and subjects), read-only.

## 3. Demo controls

Every control is an antd `Button`. A control that sends shows a spinner until the proxy accepts the request (not until the agent finishes), then a short toast ("Sent PR #103 to 3f2a91c0, queued 2"). A send to a busy session is **not an error**: it queues, and the toast says so.

Each request carries a demo trace ID that the activity row links to, so every button press can be followed in Grafana.

**Routing of control traffic.** Every control goes to a demo-control endpoint on the proxy. The proxy sends through its own A2A forwarder, so session creation, the per-session queue and channel setup all happen in the proxy and are visible. The visualizer stands in for an external caller; it does not open its own path to the controller. (pending kc-5yj.12.12: owner decisions say session-bearing requests ideally bypass the proxy via agentgateway, which would make PR clicks un-queueable.) Endpoints, defined in `ai/architecture/ui.md`: `POST /ui/api/demo/pr`, `POST /ui/api/demo/incident`, `POST /ui/api/demo/forget-sessions`, and `POST /ui/api/kv/{namespace}/{name}/clear` (the clear contract is owned by `ai/architecture/kv-store.md`). Every browser endpoint sits under `/ui/api/` so one ALB path rule covers the whole UI on EC2.

### 3.1 PR review: webhook-handler role

| Control | Test ID | What it sends, and to where | What the viewer sees change |
| --- | --- | --- | --- |
| **+ New PR on repo A** / **repo B** | `pr-new-pr-a`, `pr-new-pr-b` | Makes up the next PR for that repo (numbers `#101…` for A, `#201…` for B; title and author from a small fixed list) and sends it as one line of JSON, the body the agent prompts expect: `{"repo":"A","pr":101,"title":"...","author":"..."}` (`ai/architecture/agents-and-harness.md`). Looks up the repo in the repo -> session cache. **Miss:** an A2A message to Agent `pr-reviewer` with no `session_id`; the proxy creates the session, names it (for example `repo A reviews`), and the new session ID goes into the cache. **Hit:** the same message with the cached `session_id`. If that session is busy the proxy holds the message in its queue. | Miss: a new session card appears under `pr-reviewer` in "starting", then "working"; the cache row fills with the short ID. Hit: the existing card's queue count goes up if busy, or it switches to "working". An activity row "visualizer -> pr-reviewer <id> PR #n" appears. From phase 5, object boxes appear as the session fetches context. When the review lands, an entry is added to the reviews box, the queue count drops by one and the next queued PR becomes "handling". From phase 2, KV rows under the session's prefix appear or change. |
| **Forget sessions** | `pr-forget-sessions` | Clears the repo -> session cache in the proxy. Nothing is sent to kagent; old sessions stay (kagent's normal expiry). Disabled while any PR session has a non-empty queue, with a tooltip saying why, because the proxy never drops messages. | Cache rows go back to "(none yet)". Old session cards fade to 50 % and move under a collapsed "earlier sessions (n)" row. The next PR click creates a new session. |
| **Clear KV store pr-tips** (phase 2+) | `pr-clear-kv` | The demo-only proxy admin endpoint that deletes every key in KVStore `pr-tips`. A confirm popover first ("Removes all tips, including the seeded ones. `make demo-seed` restores them."). | The KV table empties and shows its empty state. An activity row "admin cleared pr-tips (n keys)". |

### 3.2 Incident response: alert-sender role

The alert sender picks the responder from the alert and keeps one session per responder in the responder -> session cache.

| Control | Test ID | What it sends, and to where | What the viewer sees change |
| --- | --- | --- | --- |
| **! Gateway API controller crashed** | `inc-alert-gateway` | An alert as one line of JSON, `{"alert_id":"alert-0001","title":"Gateway API controller crashed","service":"gateway-api-controller","severity":"critical"}`, to `platform-incident-responder`. Every press gets a fresh `alert_id` from a proxy counter, because the responder derives the incident ID from it (`inc-<digits>`). **Miss:** no `session_id`, so the proxy runs channel setup: one session per listener Agent of Channel `platform-incidents`, waits until they are up, creates the channel instance, sends the alert to the writer and returns the writer's session ID, which goes into the cache. **Hit:** sent with the cached `session_id` (queued if busy). | Miss: a new row in the graph. Listener cards appear first in "starting", then the channel box, then the responder session. Then the run: the responder goes "working"; an `incident/inc-<n>` row appears in the registry ("active"); a publish edge pulses into the channel box, delivery edges fan out to the three listeners (queue badges if one is busy); specialists go "working"; reply edges come back to the responder one by one from the specialists the alert type concerns. `security-specialist` ignores every alert in this script, so its card shows a delivery and no reply, which shows listeners filtering on their prompt; activity rows for each step. |
| **! 503s on the external load balancer** | `inc-alert-503` | The same JSON shape with title "503s on the external load balancer" and a fresh `alert_id` (service and severity values as in `agents-and-harness.md`), to `edge-incident-responder` and Channel `edge-incidents`. The responder treats it as dependent while an active `kubernetes` incident mentions Gateway API or ingress. | First press (incident still in KV): setup for the edge row as above, the responder reads the registry (a brief "read" mark on the registry panel), finds the gateway incident, and writes a row such as `alert/<id>` "dependent on inc-<n>, noted, not triaged". No publish, no deliveries: the edge listeners stay idle, which is the point. Second press after Clear KV: the cached session is reused, the responder registers its own incident and fans out to its listeners. |
| **Clear KV store incident-registry** | `inc-clear-kv` | The demo-only proxy admin endpoint for KVStore `incident-registry`. The only write path outside the agents. Confirm popover. | The registry table empties. An activity row "admin cleared incident-registry (n keys)". |
| **Forget sessions** | `inc-forget-sessions` | Clears the responder -> session cache. Disabled while any queue in the view is non-empty. | Cache shows "(none yet)"; existing rows fade and collapse under "earlier runs (n)". The next alert runs channel setup again. |

The four-step demo script from the owner decisions is then: gateway, 503s, Clear KV, 503s. A small "Script" hint in the controls panel numbers the buttons 1 to 4 in that order (text only, no automation).

### 3.3 Policy probes (phases 4 and 6)

With correct prompts no agent tries a forbidden action, so a denial needs a prompt. A "Policy probes" panel appears in each scenario view once the matching primitive is enforced (pending kc-5yj.12.13):

| Control | Test ID | Phase | What it sends | Expected denial |
| --- | --- | --- | --- | --- |
| **Probe: specialist reads the registry** | `probe-specialist-kv` | 4 | A direct A2A message to an existing `kubernetes-specialist` session asking it to `kv_get` from `incident-registry`. | KV read denied (specialists have no access). |
| **Probe: specialist messages the other responder** | `probe-specialist-a2a` | 4 | Asks a specialist session to `a2a_send` to `edge-incident-responder` with no session (needs `create-session`, which it lacks). | A2A `create-session` denied. |
| **Probe: PR on restricted area (repo B)** | `probe-pr-restricted` | 6 | A repo B PR whose routing-table entry names an object `pr-reviewer` is not granted. | `object_fetch` denied; the review still lands, saying context was unavailable. |

Probes are disabled, with a tooltip, until the session they need exists.

### 3.4 Global

| Control | Test ID | Effect |
| --- | --- | --- |
| Theme toggle | `theme-toggle` | Dark/light; local only. |
| Pause feed | `activity-pause` | Freezes the activity strip's scrolling (data keeps arriving; a "n new" chip shows). Local only. |

There is no "full reset" button. A full reset (sessions, KV seed, objects) is `make demo-reset`, which also leaves the proxy's caches empty. The page notices the reset (all caches empty, sessions gone) and shows the empty states.

## 4. What is visualized

### 4.1 Sessions grouped by Agent

- An Agent is a card (antd card look, `surfaceCard` gradient, `radius.lg`, lucide `Bot`), header `namespace/name` with the namespace in `textMuted`.
- A session is a chip or card inside it: short ID in `font.mono`, readable name, and a state:
  - **starting** (being created or waking from its snapshot): `textMuted`, dashed border;
  - **working** (a turn is running): `primaryText` ring with a slow pulse;
  - **idle** (quiesced, which kagent does after every turn): `border`, no ring;
  - **failed** (last turn ended in error): `dangerText` ring and the error text in the inspector.
- Each session shows **who created it**: the visualizer (webhook/alert sender), channel setup (listener), or another session via `a2a_send` (with the caller's short ID).
- Layout is fixed lanes, not force-directed, so nothing moves when something new arrives. New sessions append at the bottom of their group and fade in over 200 ms.
- Clicking a session opens the **inspector** (antd `Drawer`, right side): full UUID with a copy button, Agent, creator, parent and depth, created time, state, queue contents (sender and preview of each held message), loaded objects, its KV keys, and links "Open in kagent ->" (`/agents/:id/chat`), "Trace ->" (latest turn) and "Logs ->" (Grafana logs filtered to the session).

### 4.2 A2A messages, replies and channel deliveries

- Each message is an activity row and a pulse along its edge in the graph (a 6 px dot travelling the edge in 600 ms, in the direction of the data). Edges are aggregated per pair with a count; a message is a pulse, not a new edge.
- Kinds, each with its own label, icon and line style (section 5): **send** (`a2a_send`, or a visualizer request), **reply delivery** (the proxy delivering a callee's reply into the caller session), **publish** (`channel_publish`), **delivery** (one per listener), **queued** (held because the target is busy) and **delivered from queue**.
- A row shows time, sender Agent and short session ID, target, kind, a one-line preview of the text (the caller envelope line is stripped from the preview and shown as the sender instead), and "trace ->". Clicking the row expands the full message text; for a publish, the JSON payload is shown pretty-printed.
- Loop-guard stops show as a warning-pill row: "Loop guard: depth 9 > max 8, not sent".

### 4.3 Per-session queue counts

- A badge on every session: `q 0` muted, `q n` in the info pill triple when n > 0. A "retrying" dot appears while the proxy is retrying (about every 3 s).
- The count goes up when a message is held and down when it is delivered. The inspector lists the held messages in order.

### 4.4 Loaded-object boxes (phase 5+)

- Inside each PR session card, one small box per object loaded into the session's data directory: lucide `Package`, object name, version. Boxes appear in the order fetched.
- A box first appears in a dashed "fetching" style when the proxy issues the claim check, labelled "claim check issued". That is the baseline. It turns solid only if the phase-0 spike finds a way to confirm the download (for example an egress or RustFS access log); see section 8.
- A denied fetch (phase 6) draws a box in the denial style (section 4.7).

### 4.5 KV contents, live (phase 2+)

- One antd `Table` per KVStore in the scenario view: key (mono), value (truncated, full on hover), last writer (short session ID, or "seed"/"admin"), and time. Sorted by key, so the prefix groups each session's keys together.
- A changed row flashes its background once (`accentBg`, 1 s). A new row slides in. A deleted row fades out.
- A read by an agent shows as a brief "read by 8e3f…" tag on the row, if the data source provides reads (section 8).
- Values are shown in full; this is a demo with made-up content.

### 4.6 Activity strip and reviews box

- The **activity strip** is a virtualized antd `List`, newest at the top, filter chips per kind (All, A2A, Channel, KV, Objects, Denied). It holds the last 500 rows in the browser.
- The **reviews box** (PR view) holds every review the proxy has received: time, repo, PR number, handling session, the review text (markdown rendered like kagent's chat, short), and "trace ->". The reviewer posts each review with the demo-only MCP tool `demo_post_review{repo, pr, summary}` (defined in `ai/architecture/mcp-layer.md`), and the proxy pushes it to the box. Before phase 5 the text is just "Reviewed PR #n" because the reviewer loads no context.

### 4.7 Denials (phase 4+)

A denial is the guard working, so it looks calm:

- **Copy:** "Blocked by policy", never "Error" or "Failed".
- **Activity row and card:** the quiet danger pill triple (`dangerBg`, `dangerBorder`, `dangerText`) with lucide `ShieldX`:

  > Blocked by policy · 17:04:11
  > `kubernetes-specialist` (a0c4e1f2) tried **read** on KVStore `incident-registry`
  > No rule grants `read` to Agent `kagent/kubernetes-specialist`. [Rules] [Trace ->]

- **On the graph:** the attempted edge is drawn dashed and stops short of its target at a small shield, which pulses once (scale 1 to 1.15 to 1, 300 ms). It stays 10 s, then becomes a count badge on the edge. On a KV table or object box the shield sits on the panel header.
- Identical denials (same subject, verb, object) collapse into one card with "×n".
- No full-screen flash, shake, sound or filled red.
- A request rejected because the caller's identity could not be verified uses a stronger tone (danger border, "Identity rejected"), since that means something is actually wrong.

### 4.8 Links to traces in Grafana

- Every activity row, review entry, denial card and session inspector has "Trace ->", opening the trace in Grafana (otel-lgtm) in a new tab. A session -> session -> reply chain, including async replies and channel deliveries, opens as one trace.
- The inspector also has "Logs ->" for the session, and the footer health items link to each component's logs.
- If a row has no trace ID yet (telemetry lag), the link shows "trace pending" in `textMuted` and fills in when the data arrives.

## 5. Visual language

Taken from kagent's tokens; nothing new except where stated.

| Element | Look | Hue token | lucide icon |
| --- | --- | --- | --- |
| Agent | card, `surfaceCard`, `radius.lg` | `text`, namespace `textMuted` | `Bot` |
| Session | card or chip, `bgElevated`, `border` | state ring (4.1) | `MessageSquare` |
| A2A send / reply | solid edge, 2 px, arrowhead | `primaryText` | `ArrowRightLeft` |
| Channel box | stadium shape with the Channel name | `infoText` | `Radio` |
| Publish / delivery | dotted edge | `infoText` | `Send` / `BellRing` |
| Queue badge | pill | info triple | `ListOrdered` |
| KV table | antd Table in a card | `accentText` header | `Database` |
| Object box | small box | `accentText` | `Package` |
| Denial | dashed edge ending at a shield; quiet pill | danger triple | `ShieldX` |
| Loop-guard stop | pill | warning triple | `Gauge` |
| Enforced badge | pill | success triple | `ShieldCheck` |

Rules:

- Red and amber mean only denial, loop guard and "open" mode. Green means only "enforced" and "ok". Primitives never use status colours.
- `font.body` everywhere, `font.mono` for IDs, keys and versions. Labels at least 13 px.
- Motion is limited to: edge pulses, the one-time denial pulse, fade-ins, and row flashes. `prefers-reduced-motion` replaces all of it with plain opacity steps.
- Spacing on kagent's 4 px scale (`space(n)`), radii 8/10/12.

## 6. What each phase shows

Cumulative, matching the owner-decisions phase table. Each phase's e2e tests cover what it adds here.

| Phase | The UI adds |
| --- | --- |
| 0 | The shell (header, footer, theme) and the **System** view only: backend health, the kagent Agent list, and "Recent traces" from telemetry, which is the visible result of the live-view-from-telemetry spike. No demo controls. |
| 1 | **PR review** tab: "New PR on repo A/B", "Forget sessions", the repo -> session cache, sessions under `pr-reviewer` with state and queue counts, the reviews box (text "Reviewed PR #n"), the activity strip with A2A rows, trace links, and the inspector. Policy badge "A2A: open". |
| 2 | The `pr-tips` KV table with the seeded tips and each session's own keys, and "Clear KV store pr-tips". Badge "KV: open". |
| 3 | **Incident response** tab: both alert buttons, "Clear KV store incident-registry", "Forget sessions", the responder cache, the channel-row graph with publish, delivery and reply edges, and the registry table. Badge "Channel: open". |
| 4 | Badges switch to "enforced" for A2A, KV and Channel. Denial rows, cards and shields. The "Policy probes" panel for scenario C (pending kc-5yj.12.13). Rules popovers in the System view. |
| 5 | Loaded-object boxes in PR session cards and the object filter chip. Reviews now cite the context they loaded. Badge "Object: open". |
| 6 | "Object: enforced", object denials, and the restricted-area PR probe. |
| 7 | Polish: presenter mode (`P` key: hides the activity strip, labels 15 px), URL state for the selected session (`?session=<uuid>`), final visual pass for the screen recording. The optional kagent UI extension is separate and may reuse the same components. |

## 7. Empty, loading and disconnected states

| State | What the viewer sees |
| --- | --- |
| First load | antd `Skeleton` blocks in each panel's shape, for at most a few seconds. |
| PR view, no sessions yet | Sessions panel: "No review sessions yet. Press **New PR on repo A** to play a webhook." Cache rows show "(none yet)". Reviews box: "Reviews appear here." |
| Incident view, no sessions yet | Graph area: "No incidents yet. Press **Gateway API controller crashed** to send the first alert." |
| KV store empty | "No keys in `pr-tips`." Plus, for `pr-tips` only, "Run `make demo-seed` to restore the seeded tips." |
| No collab objects found (for example a phase-3 tab with no Channels applied) | The view shows "Channel `platform-incidents` not found in the cluster" with the `kubectl apply` hint, and its controls are disabled. |
| A backend unhealthy | Footer item turns danger with its name; controls that need it are disabled with a tooltip ("agentgateway unreachable"). The rest of the page keeps working. |
| Telemetry behind or down | Header shows a warning pill "Telemetry delayed"; trace links show "trace pending". Proxy-sourced widgets (caches, queues, KV) keep updating. |
| Live updates dropped | Pill "Reconnecting… (n)" in warning colours, retry with backoff up to 15 s. The page stays but desaturates 20 % and controls are disabled. On reconnect it reloads the current state and toasts "Caught up". |
| Proxy unreachable more than 30 s | Pill "Offline, showing state as of 17:04:52", a Retry button, controls disabled. Never silently stale. |
| Proxy restarted (state lost) | On reconnect the page detects the new proxy instance, clears everything and toasts "Proxy restarted; earlier history is gone". |
| A control request fails | An antd `message` error with the reason ("pr-reviewer not found", "loop guard"), and an activity row. Busy targets are queued, not failures. |

## 8. Data the widgets need (UI level)

The visualizer reads one state snapshot on load (`GET /ui/api/snapshot`), then one live stream (`GET /ui/api/events`, server-sent events, resumable), plus `GET /ui/api/health` for the footer and the Grafana base URL. The sources are telemetry (traces, metrics, logs, Kubernetes events) and the proxy; `ai/architecture/ui.md` and `ai/architecture/observability.md` decide which and define the contract.

| Widget | Needs |
| --- | --- |
| Session cards and graph | Agents; sessions per Agent with full UUID, readable name, creator, parent and depth, state (starting/working/idle/failed) |
| Edges and activity rows | per message: time, kind, sender and target (Agent and session), channel and instance for publish and delivery, text preview and full text, trace ID |
| Queue badges | live count per session, retrying flag, held messages for the inspector |
| Caches | repo -> session and responder -> session, held in the proxy |
| KV tables | key, value, last writer, time, per store; clears; reads if available |
| Object boxes | object and version per session, claim-check time (`/ui/api/objects/loaded`); download confirmation only if the phase-0 spike provides it |
| Reviews box | repo, PR, session, text, time, trace ID |
| Denials | subject Agent and session, verb, primitive, object, reason, time, trace ID |
| Header and footer | policy mode per primitive, backend health, phase, build, Grafana base URL |

Proxy-internal facts (caches, queues, KV values, claim checks, reviews, denials) are expected from the proxy. Telemetry is expected for session state, messages that do not pass through the proxy, trace IDs and download confirmation. If the phase-0 spike shows telemetry cannot provide one of these in time for a live view, the widget falls back to proxy data or shows the degraded state above; the observability writer files the bead.

## 9. Playwright testability

### 9.1 Test IDs

kagent's convention (`ui/playwright/README.md`): drive by `data-testid` (kebab case), assert on visible text. Every element below has a stable ID; dynamic parts use the full UUID or the store/key name, never a list index.

- Shell: `tab-pr`, `tab-incident`, `tab-system`, `connection-status`, `policy-badge-a2a|kv|channel|object`, `grafana-link`, `theme-toggle`, `footer-health-<proxy|controller|agentgateway|telemetry>`.
- Controls: the IDs in section 3 (`pr-new-pr-a`, `pr-new-pr-b`, `pr-forget-sessions`, `pr-clear-kv`, `inc-alert-gateway`, `inc-alert-503`, `inc-clear-kv`, `inc-forget-sessions`, `probe-*`), and `confirm-ok` on confirm popovers.
- Caches: `pr-cache-row-a`, `pr-cache-row-b` (text is the short ID or "(none yet)"); `inc-cache-row-<agent-name>`.
- Sessions: `agent-group-<agent-name>`, `session-card-<uuid>` with children `session-state`, `session-queue-count`, `session-handling`, `session-objects`, `object-box-<object-name>`.
- Graph: `channel-row-<channel-instance-id>`, `channel-box-<channel-name>`, `edge-<kind>-<from-uuid>-<to-uuid>` with a `data-count` attribute.
- KV: `kv-table-<store>`, `kv-row-<store>-<key>` with `kv-value`, `kv-writer`.
- Reviews: `review-list`, `review-item-<repo>-<pr-number>`.
- Activity: `activity-list`, `activity-row` items with `data-kind` and `data-trace-id` attributes, filter chips `activity-filter-<kind>`.
- Denials: `denial-card` with `data-verb`, `data-object`, `data-subject`, and `denial-count`.
- Inspector: `session-inspector`, `inspector-uuid`, `inspector-open-kagent`, `inspector-trace-link`, `inspector-logs-link`.
- States: `empty-<panel>`, `state-reconnecting`, `state-offline`, `state-telemetry-delayed`.

### 9.2 Flows the e2e tests drive (real cluster, real Haiku)

They assert outcomes, not wording of model output.

1. **Phase 0:** System view loads; all four `footer-health-*` read "ok"; the Agent list contains the demo Agents; at least one recent trace has a working Grafana link.
2. **Phase 1, PR basic:** click `pr-new-pr-a`; `pr-cache-row-a` gets a short ID; one `session-card` appears and reaches idle; `review-item-a-101` appears. Click again; no new session card; `review-item-a-102` names the same session.
3. **Phase 1, queueing:** click `pr-new-pr-a` three times fast; `session-queue-count` rises above 0 and returns to 0; three reviews arrive in PR order, all from one session.
4. **Phase 1, two repos:** A and B produce two sessions; `pr-forget-sessions` then a new A click produces a third.
5. **Phase 2, KV:** seeded rows exist in `kv-table-pr-tips`; after a review, at least one key under the session's 8-character prefix exists; `pr-clear-kv` + `confirm-ok` empties the table.
6. **Phase 3, incident script:** `inc-alert-gateway` creates three listener cards and a responder session; an `incident/` row appears; delivery edges to all three listeners and at least one reply edge appear. `inc-alert-503` creates the edge row but no delivery edges, and a "dependent" row appears. `inc-clear-kv` empties the registry. `inc-alert-503` again reuses the cached session and produces delivery edges.
7. **Phase 4, denials:** badges read "enforced"; each probe produces a `denial-card` with the expected verb and object, and the target state is unchanged (no registry key written).
8. **Phase 5, objects:** a repo A PR shows `object-box-*` for the objects its routing table names; a second PR on A fetches nothing new.
9. **Phase 6, object denial:** `probe-pr-restricted` shows a denial card for `object_fetch` and the review still arrives.
10. **Every e2e test** fails on any browser console error, and checks that each `data-trace-id` it touched resolves in Grafana at least once per run.

### 9.3 Component tests (mocked backend)

Run without a cluster, against a mocked proxy and telemetry (MSW, as kagent's UI does, opt-in only and labelled "Mock data" on the page):

- every empty, loading, reconnecting, offline, telemetry-delayed and proxy-restarted state in section 7;
- denial card text, ×n collapse and the identity-rejected tone;
- queue badge up and down, and the "Forget sessions" disabled-while-queued rule;
- the KV table's add, change, delete and clear rendering;
- the reviews box auto-scroll and "Jump to latest";
- the graph with many sessions (for example 40 across both channels): no overlapping cards;
- dark and light screenshots of each view;
- reduced motion: no pulses are drawn.

## 10. Open items

- kc-5yj.12.12: control traffic for session-bearing PR requests must pass through the proxy for queueing to work. This spec assumes it does.
- kc-5yj.12.13: which probes provoke denials in phases 4 and 6.
- Review delivery: the demo-only tool `demo_post_review` (owner decisions left the mechanism TBD; defined in `ai/architecture/mcp-layer.md`).
- Demo names (Agents, Channels, stores, objects) are aligned with `ai/architecture/agents-and-harness.md` and `kv-store.md`. Objects in `pr-context`: `repo-a-snapshot`, `repo-a-architecture`, `repo-b-snapshot`, `repo-b-architecture`, `coding-standards`.
- Login in front of `/ui` on EC2 is undecided (owner decisions).

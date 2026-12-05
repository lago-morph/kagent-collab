# kagent-collab visualizer and demo controls (UI spec v0.3)

Names in this file follow the central [glossary](glossary.md). Source of truth: [owner-decisions.md](owner-decisions.md).

The visualizer is a single-page app served by the collab proxy at `/ui`. It does two jobs:

- **It shows** what the collaboration primitives are doing: sessions grouped by Agent, A2A messages and their automatic replies, channel deliveries, per-session queues, KV contents, loaded and uploaded objects, review messages and policy denials.
- **It drives** the demo. Its buttons play the outside world: the webhook handler in the PR scenario and the alert sender in the incident scenario. It also has the clear and forget actions.

This file covers what the viewer sees and what each control does. The backend contract is in [architecture/ui.md](architecture/ui.md) and [architecture/observability.md](architecture/observability.md). The browser talks only to its backend, which is the collab proxy itself.

## 1. Ground rules

- **Stack:** kagent's own UI stack, at the versions in kagent v1.0.1 `ui/package.json`: Vite, React 19, TypeScript, antd 6, Emotion (`css` prop), lucide-react. One added dependency: `@xyflow/react` for the session graph. No Tailwind, no shadcn, no mermaid or chart.js for the graph.
- **Tokens:** a verbatim copy of kagent `ui/src/theme/theme.ts`, with a header comment naming the source version. The app wraps itself in antd `ConfigProvider theme={antdThemeFor(mode)}` and Emotion `ThemeProvider theme={themeFor(mode)}`. Components read colours, radii and fonts only from tokens.
- **Browser:** Chrome only. No colour-blind accommodation (owner decision), but meaning never depends on colour alone anyway, because every element also has a label or icon.
- **One shared view.** The demo-control state (which repo or responder maps to which session) lives in the proxy, not in the browser. A page reload, or a second viewer on another laptop, sees the same caches, sessions and history. Anyone with the page open can press the buttons. Nothing survives a proxy restart, and that is fine.
- **Real messages only.** Everything shown as a message arrived as a real message through the proxy: an `a2a_send`, a channel delivery, a demo-control request, or an automatic reply. A PR review is `pr-reviewer`'s automatic reply to the PR request. Every button sends a real message, and its reply comes back to the proxy. The whole page is driven by the proxy's own live event stream. Traces and logs are only for debugging and the "Trace ->" and "Logs ->" links to Grafana; no text and no animation ever comes from them.
- **Say when data is not live.** Following kagent's `ui/AGENTS.md`, the page never shows stale or mocked data as if it were live (see section 7).
- **Not a security boundary.** The visualizer has no login. On EC2 it is public on a disposable, short-lived account; access can be restricted later if wanted.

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

- The **sessions panel** is one Agent group (the PR scenario has one Agent, `pr-reviewer`). Each session is a card with its short ID (`short_id`, the last 8 hex characters of the UUID; see the glossary), its readable name, state, queue count, the PR it is handling, the PRs queued behind it, and its loaded-object boxes.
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
|  +------------------+                  |   up: [inc-0001-kubernetes]|  dependent on inc-0001 |
|                       ----deliver----> | infrastructure-specialist|  |   by 8e3f…  17:05       |
|                       <---reply------- |   77d9… working q1      |   +-- INCIDENT REPORTS -----+
|                                        |   up: [inc-0001-infra…] |   | inc-0001-kubernetes     |
|                       ----deliver----> | security-specialist     |   |   a0c4…  uploaded 17:03 |
|                       <---reply------- |   (not processing)      |   |                         |
|                                        |   c2e8… idle  q0        |   | inc-0001-infrastructure |
|                                        +-------------------------+   |   77d9…  issued   17:03 |
|  edge-incident-responder          channel edge-incidents             |                         |
|  +------------------+                  +-------------------------+   |                         |
|  | 8e3f… idle       |                  | infrastructure-specialist|  |                         |
|  +------------------+                  | security-specialist     |   |                         |
|                                        +-------------------------+   |                         |
+-------------------------------------------------------------------+---------------------------+
| ACTIVITY  [All] [A2A] [Channel] [KV] [Objects] [Denied]                                   |
| 17:03:12 platform-incidents  publish -> 3 listeners  {"incident_type":"kubernetes",...}   |
| 17:03:40 infrastructure-specialist 77d9… -> platform-incident-responder 5b1e02aa  reply   |
+-------------------------------------------------------------------------------------------+
```

- **Rows are channel instances.** Each row has the writer (responder) session on the left and the channel's listener group on the right, labelled with the `Channel` name. A second channel instance of the same Channel (for example after "Forget sessions") gets its own row, newest at the bottom, and older rows fade to 50 %.
- The same specialist Agent appears in both rows as **separate sessions**, as the owner decisions require. Each listener card names the Agent and its session's short ID.
- **Edges:** publish (writer to channel box), delivery (channel box to each listener, drawn as a fan of short edges), and reply (each listener's automatic reply back to the responder session, matched to the publish by `in_reply_to`). The responder's own reply to the alert is drawn back to the alert sender (the responder cache row). See section 5 for shapes.
- **Uploaded-object boxes** (from phase 5, objects): on each specialist card, one box per incident report the session uploaded to ObjectStore `incident-reports` (section 4.4).
- **Incident reports panel** (from phase 5): a list of the objects in `incident-reports` that sessions uploaded during this proxy's lifetime, newest first: object name, uploading session's short ID, state (`issued` or `uploaded`), time and "trace ->".

### 2.4 System view

The minimal page from phase 0 (foundations and spikes), kept later as the place to check the setup before a demo:

```
+-- BACKENDS -----------------------------+-- AGENTS (kagent) --------------------------------+
| proxy          ok   build 1a2b3c4d      | kagent/pr-reviewer             3 sessions  ->    |
| controller     ok   kagent v1.0.1       | kagent/platform-incident-responder 1 session ->   |
| agentgateway   ok                       | ...                                               |
| telemetry      ok   collector, Grafana  |                                                   |
+-- COLLAB OBJECTS -----------------------+-- RECENT TRACES (proxy trace IDs) ----------------+
| KVStore pr-tips          enforce        | 17:04:11 a2a_send pr-reviewer ...   trace ->      |
| Channel platform-incidents open         | 17:04:02 object_fetch ...           trace ->      |
| ObjectStore pr-context   enforce        |                                                   |
| ObjectStore incident-reports enforce    |                                                   |
+-----------------------------------------+---------------------------------------------------+
```

- Agents link to kagent's Agent page (`/agents/:namespace/:name`). Sessions link to the kagent chat (`/agents/:id/chat`, with the full session UUID).
- Collab objects show kind, name, policy mode and a "rules" popover listing the access rules (verbs and subjects), read-only. For an Agent this is its `collab.kagent.dev/access` annotation: the Agents it accepts A2A messages from.

## 3. Demo controls

Every control is an antd `Button`. A control that sends shows a spinner until the proxy accepts the request (not until the agent finishes), then a short toast ("Sent PR #103 to 3f2a91c0, queued 2"). A send to a busy session is **not an error**: it queues, and the toast says so.

Each request carries a demo trace ID that the activity row links to, so every button press can be followed in Grafana.

**Routing of control traffic.** Every control goes to a demo-control endpoint on the proxy, and every button sends a real message. The proxy hands it to its own external entry (the same code agentgateway reaches), so session creation, the per-session queue and channel setup all happen in the proxy and are visible. The visualizer stands in for an external caller; it does not open its own path to the controller. Endpoints, defined in [architecture/ui.md](architecture/ui.md): `POST /ui/api/demo/pr`, `POST /ui/api/demo/incident`, `POST /ui/api/demo/forget-sessions`, and `POST /ui/api/kv/{namespace}/{name}/clear` (the clear contract is owned by [architecture/kv-store.md](architecture/kv-store.md)). Every browser endpoint sits under `/ui/api/` so one ALB path rule covers the whole UI on EC2.

### 3.1 PR review: webhook-handler role

| Control | Test ID | What it sends, and to where | What the viewer sees change |
| --- | --- | --- | --- |
| **+ New PR on repo A** / **repo B** | `pr-new-pr-a`, `pr-new-pr-b` | Makes up the next PR for that repo (numbers `#101…` for A, `#201…` for B; title and author from a small fixed list) and sends it as one line of JSON, the body the agent prompts expect: `{"repo":"A","pr":101,"title":"...","author":"..."}` ([architecture/agents-and-harness.md](architecture/agents-and-harness.md)). Looks up the repo in the repo -> session cache. **Miss:** an A2A message to Agent `pr-reviewer` with no `session_id`; the proxy creates the session, names it `pr-<repo>-<first 8 of the actionId>` ([architecture/ui.md](architecture/ui.md)), and the new session ID goes into the cache. **Hit:** the same message with the cached `session_id`. If that session is busy the proxy holds the message in its queue and retries about every 3 s. The session's automatic reply to this message is the review. | Miss: a new session card appears under `pr-reviewer` in "starting", then "working"; the cache row fills with the short ID. Hit: the existing card's queue count goes up if busy, or it switches to "working". An activity row "visualizer -> pr-reviewer <id> PR #n" appears. From phase 5 (objects), object boxes appear as the session fetches context. When the session's turn ends, its reply arrives as the review: an entry is added to the reviews box, the queue count drops by one and the next queued PR becomes "handling". From phase 2 (KV), KV rows under the session's prefix appear or change. |
| **Forget sessions** | `pr-forget-sessions` | Clears the repo -> session cache in the proxy. Nothing is sent to kagent; old sessions stay (kagent's normal expiry). Disabled while any PR session has a non-empty queue, with a tooltip saying why, because the proxy never drops messages. | Cache rows go back to "(none yet)". Old session cards fade to 50 % and move under a collapsed "earlier sessions (n)" row. The next PR click creates a new session. |
| **Clear KV store pr-tips** (from phase 2, KV) | `pr-clear-kv` | The demo-only proxy admin endpoint that deletes every key in KVStore `pr-tips`. A confirm popover first ("Removes all tips, including the seeded ones. `make demo-seed` restores them."). | The KV table empties and shows its empty state. An activity row "admin cleared pr-tips (n keys)". |

### 3.2 Incident response: alert-sender role

The alert sender picks the responder from the alert and keeps one session per responder in the responder -> session cache.

| Control | Test ID | What it sends, and to where | What the viewer sees change |
| --- | --- | --- | --- |
| **! Gateway API controller crashed** | `inc-alert-gateway` | An alert as one line of JSON, `{"alert_id":"alert-0001","title":"Gateway API controller crashed","service":"gateway-api-controller","severity":"critical"}`, to `platform-incident-responder`. Every press gets a fresh `alert_id` from a proxy counter, because the responder derives the incident ID from it (`inc-<digits>`). **Miss:** no `session_id`, so the proxy runs channel setup: one session per listener Agent of Channel `platform-incidents`, creates the channel instance, sends the alert to a new writer session and returns its session ID, which goes into the cache. **Hit:** sent with the cached `session_id` (queued if busy). | Miss: a new row in the graph. Listener cards appear first in "starting", then the channel box, then the responder session. Then the run: the responder goes "working"; an `incident/inc-<n>` row appears in the registry ("active"); a publish edge pulses into the channel box, delivery edges fan out to the three listeners (queue badges if one is busy); specialists go "working". From phase 5 (objects), each specialist the alert type concerns uploads its report: an uploaded-object box appears on its card (dashed, then solid) and a row appears in the incident reports panel. When each specialist's turn ends, its output comes back to the responder as an automatic reply (naming the report, from phase 5), and the responder's queue badge rises if replies land close together. `security-specialist` ignores every alert in this script: its reply is exactly "not processing this message", drawn as a normal short reply edge, which shows listeners filtering on their prompt; the responder ignores such replies. When the responder's turn ends, its reply comes back as a row "reply to alert sender". Activity rows for each step. |
| **! 503s on the external load balancer** | `inc-alert-503` | The same JSON shape with title "503s on the external load balancer" and a fresh `alert_id` (service and severity values as in [architecture/agents-and-harness.md](architecture/agents-and-harness.md)), to `edge-incident-responder` and Channel `edge-incidents`. The responder treats it as dependent while an active `kubernetes` incident mentions Gateway API or ingress. | First press (incident still in KV): setup for the edge row as above, the responder reads the registry, finds the gateway incident, and writes a row such as `alert/<id>` "dependent on inc-<n>, noted, not triaged". No publish, no deliveries: the edge listeners stay idle, which is the point. Its reply ("noted, not triaged") comes back as "reply to alert sender". Second press after Clear KV: the cached session is reused, the responder registers its own incident and fans out to its listeners, which upload reports and reply as above. |
| **Clear KV store incident-registry** | `inc-clear-kv` | The demo-only proxy admin endpoint for KVStore `incident-registry`. The only write path outside the agents. Confirm popover. | The registry table empties. An activity row "admin cleared incident-registry (n keys)". |
| **Forget sessions** | `inc-forget-sessions` | Clears the responder -> session cache. Disabled while any queue in the view is non-empty. | Cache shows "(none yet)"; existing rows fade and collapse under "earlier runs (n)". The next alert runs channel setup again. |

The four-step demo script from the owner decisions is then: gateway, 503s, Clear KV, 503s. A small "Script" hint in the controls panel numbers the buttons 1 to 4 in that order (text only, no automation).

### 3.3 Global

| Control | Test ID | Effect |
| --- | --- | --- |
| Theme toggle | `theme-toggle` | Dark/light; local only. |
| Pause feed | `activity-pause` | Freezes the activity strip's scrolling (data keeps arriving; a "n new" chip shows). Local only. |

There is no "full reset" button. A full reset (sessions, KV seed, objects) is `make demo-reset`, which also leaves the proxy's caches empty. The page notices the reset (all caches empty, sessions gone) and shows the empty states.

Policy probe buttons are optional; see section 10.

## 4. What is visualized

### 4.1 Sessions grouped by Agent

- An Agent is a card (antd card look, `surfaceCard` gradient, `radius.lg`, lucide `Bot`), header `namespace/name` with the namespace in `textMuted`.
- A session is a chip or card inside it: short ID in `font.mono`, readable name, and a state:
  - **starting** (being created): `textMuted`, dashed border;
  - **working** (a turn is running): `primaryText` ring with a slow pulse;
  - **idle** (quiesced, which kagent does after every turn): `border`, no ring;
  - **failed** (the proxy's task watcher saw the last task end failed, canceled or rejected): `dangerText` ring.
- Each session shows **who created it**: the visualizer (webhook/alert sender), channel setup (listener), or another session via `a2a_send` (with the caller's short ID).
- Layout is fixed lanes, not force-directed, so nothing moves when something new arrives. New sessions append at the bottom of their group and fade in over 200 ms.
- Clicking a session opens the **inspector** (antd `Drawer`, right side): full UUID with a copy button, Agent, creator, parent and depth, created time, state, queue contents (sender and preview of each held message), loaded and uploaded objects, its KV keys, and links "Open in kagent ->" (`/agents/:id/chat`), "Trace ->" (latest turn) and "Logs ->" (Grafana logs filtered to the session).

### 4.2 A2A messages, replies and channel deliveries

- Each message is an activity row and a pulse along its edge in the graph (a 6 px dot travelling the edge in 600 ms, in the direction of the data). Edges are aggregated per pair with a count; a message is a pulse, not a new edge.
- Kinds, each with its own label, icon and line style (section 5): **send** (`a2a_send`, or a visualizer request), **reply** (the proxy delivering a callee's final output into the caller session when its task ends; a reply to the visualizer is labelled "reply to webhook handler" or "reply to alert sender"), **publish** (`channel_publish`), **delivery** (one per listener), **queued** (held because the target is busy) and **delivered from queue**. A reply names the message it answers, so clicking a reply highlights that message.
- A row shows time, sender Agent and short session ID, target, kind, a one-line preview of the text (the caller envelope line is stripped from the preview and shown as the sender instead), and "trace ->". Clicking the row expands the full message text, which the proxy kept when it forwarded the message; for a publish, the JSON payload is shown pretty-printed.
- A message kagent refused for a reason other than busy shows as a failed row and a red-tipped edge ("not delivered: <error>"). The demo is broken at that point; nothing is retried and no reply follows.
- Loop-guard stops show as a warning-pill row: "Loop guard: depth 9 > max 8, not sent" (a fan-out stop: "Loop guard: 65 sessions under one root > max 64, not sent"). The data is the refused edge ([architecture/ui.md](architecture/ui.md)).
- A turn started outside the proxy (someone chatting in the kagent UI) is not shown: no message passed through the proxy.

### 4.3 Per-session queue counts

- A badge on every session: `q 0` muted, `q n` in the info pill triple when n > 0. A "retrying" dot appears while the proxy is retrying a busy session (about every 3 s).
- The count goes up when a message is held and down when it is delivered. The inspector lists the held messages in order.

### 4.4 Object boxes (from phase 5, objects)

- **Loaded objects** (PR sessions): inside each PR session card, one small box per object fetched into the session's data directory: lucide `Package`, object name. Boxes appear in the order fetched, in a dashed style labelled "claim check issued". The proxy mints the download claim check but does not see the download itself (confirming downloads is optional, section 10).
- **Uploaded objects** (specialist sessions): one box per incident report the session uploaded, lucide `Upload`. Dashed "upload claim check issued" when the proxy mints the upload claim check, solid "uploaded" once the proxy sees the object in the bucket. A claim check that expires without an upload stays dashed with "not uploaded".
- A denied fetch or upload (phase 6, enforcement for object stores) draws a box in the denial style (section 4.7).

### 4.5 KV contents, live (from phase 2, KV)

- One antd `Table` per KVStore in the scenario view: key (mono), value (truncated, full on hover), last writer (short session ID, or "seed"/"admin"), and time. Sorted by key, so the prefix groups each session's keys together.
- A changed row flashes its background once (`accentBg`, 1 s). A new row slides in. A deleted row fades out.
- Values are shown in full; this is a demo with made-up content.

### 4.6 Activity strip and reviews box

- The **activity strip** is a virtualized antd `List`, newest at the top, filter chips per kind (All, A2A, Channel, KV, Objects, Denied). It holds the last 500 rows in the browser.
- The **reviews box** (PR view) holds every review the proxy has received: time, repo, PR number, handling session, the review text (markdown rendered like kagent's chat, short), and "trace ->". A review is `pr-reviewer`'s automatic reply to a PR request: the proxy reads the session's final output when its task ends and matches it to the PR by `in_reply_to`. That is the only source of review text. Before phase 5 (objects) the text is just "Reviewed PR #n" because the reviewer loads no context.

### 4.7 Denials (from phase 4, enforcement for A2A, KV and channels)

A denial is the guard working, so it looks calm. Phases 4 and 6 (enforcement) are always built and tested; any denial that happens is drawn as below. Provoking one on purpose is optional (section 10).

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

- Every activity row, review entry, denial card, object box and session inspector has "Trace ->", opening the trace in Grafana (otel-lgtm) in a new tab. A session -> session -> reply chain, including automatic replies and channel deliveries, opens as one trace.
- The inspector also has "Logs ->" for the session, and the footer health items link to each component's logs.
- If a row has no trace ID yet, the link shows "trace pending" in `textMuted` and fills in when the data arrives.

## 5. Visual language

Taken from kagent's tokens; nothing new except where stated.

| Element | Look | Hue token | lucide icon |
| --- | --- | --- | --- |
| Agent | card, `surfaceCard`, `radius.lg` | `text`, namespace `textMuted` | `Bot` |
| Session | card or chip, `bgElevated`, `border` | state ring (4.1) | `MessageSquare` |
| A2A send / reply | solid edge, 2 px, arrowhead (reply: open arrowhead) | `primaryText` | `ArrowRightLeft` / `Reply` |
| Channel box | stadium shape with the Channel name | `infoText` | `Radio` |
| Publish / delivery | dotted edge | `infoText` | `Send` / `BellRing` |
| Queue badge | pill | info triple | `ListOrdered` |
| KV table | antd Table in a card | `accentText` header | `Database` |
| Loaded-object box | small box | `accentText` | `Package` |
| Uploaded-object box | small box | `accentText` | `Upload` |
| Denial | dashed edge ending at a shield; quiet pill | danger triple | `ShieldX` |
| Failed message | edge with a red tip; quiet pill | danger triple | `CircleX` |
| Loop-guard stop | pill | warning triple | `Gauge` |
| Enforced badge | pill | success triple | `ShieldCheck` |

Rules:

- Red and amber mean only denial, failed message, loop guard and "open" mode. Green means only "enforced" and "ok". Primitives never use status colours.
- `font.body` everywhere, `font.mono` for IDs, keys and versions. Labels at least 13 px.
- Motion is limited to: edge pulses, the one-time denial pulse, fade-ins, and row flashes. `prefers-reduced-motion` replaces all of it with plain opacity steps.
- Spacing on kagent's 4 px scale (`space(n)`), radii 8/10/12.

## 6. What each phase shows

Cumulative, matching the phase table in the [glossary](glossary.md#phases). Each phase's e2e tests cover what it adds here.

| Phase | The UI adds |
| --- | --- |
| 0 (foundations and spikes) | The shell (header, footer, theme) and the **System** view only: backend health, the kagent Agent list, and "Recent traces" (the proxy's own trace IDs, linked to Grafana). No demo controls. |
| 1 (A2A) | **PR review** tab: "New PR on repo A/B", "Forget sessions", the repo -> session cache, sessions under `pr-reviewer` with state and queue counts, the reviews box (text "Reviewed PR #n"), the activity strip with A2A rows, trace links, and the inspector. Policy badge "A2A: open". |
| 2 (KV) | The `pr-tips` KV table with the seeded tips and each session's own keys, and "Clear KV store pr-tips". Badge "KV: open". |
| 3 (channels) | **Incident response** tab: both alert buttons, "Clear KV store incident-registry", "Forget sessions", the responder cache, the channel-row graph with publish, delivery and reply edges, and the registry table. Badge "Channel: open". |
| 4 (enforcement for A2A, KV and channels) | Badges switch to "enforced" for A2A, KV and Channel. Denial rows, cards and shields for any denial. Rules popovers in the System view. |
| 5 (objects) | Loaded-object boxes in PR session cards, uploaded-object boxes on specialist cards, the incident reports panel, and the Objects filter chip in both views. Reviews now cite the context they loaded; specialists' replies name their reports. Badge "Object: open". |
| 6 (enforcement for object stores) | "Object: enforced", and object denials (fetch and upload) for any that happen. |
| 7 (polish) | Final visual pass. The optional items in section 10. |

## 7. Empty, loading and disconnected states

| State | What the viewer sees |
| --- | --- |
| First load | antd `Skeleton` blocks in each panel's shape, for at most a few seconds. |
| PR view, no sessions yet | Sessions panel: "No review sessions yet. Press **New PR on repo A** to play a webhook." Cache rows show "(none yet)". Reviews box: "Reviews appear here." |
| Incident view, no sessions yet | Graph area: "No incidents yet. Press **Gateway API controller crashed** to send the first alert." Incident reports panel: "Reports appear here." |
| KV store empty | "No keys in `pr-tips`." Plus, for `pr-tips` only, "Run `make demo-seed` to restore the seeded tips." |
| No collab objects found (for example a channels-phase tab with no Channels applied) | The view shows "Channel `platform-incidents` not found in the cluster" with the `kubectl apply` hint, and its controls are disabled. |
| A backend unhealthy | Footer item turns danger with its name; controls that need it are disabled with a tooltip ("controller unreachable"). The rest of the page keeps working. |
| Telemetry down | Header shows a warning pill "Telemetry delayed"; trace and log links may not resolve. Everything else keeps updating, because it all comes from the proxy. |
| Live updates dropped | Pill "Reconnecting…" in warning colours while the browser reconnects. On reconnect it catches up from the proxy. |
| Proxy unreachable | Pill "Offline, showing state as of 17:04:52", controls disabled. Never silently stale. |
| Proxy restarted (state lost) | On reconnect the page reloads the proxy's new, empty state. |
| A control request fails | An antd `message` error with the reason ("pr-reviewer not found", "loop guard"), and an activity row. Busy targets are queued, not failures. |

## 8. Data the widgets need (UI level)

The visualizer reads one state snapshot on load (`GET /ui/api/snapshot`), then one live stream (`GET /ui/api/events`, server-sent events, resumable), plus `GET /ui/api/health` for the footer and the Grafana base URL. All of it comes from the proxy, the browser's only backend.

| Widget | Needs | Comes from |
| --- | --- | --- |
| Session cards and graph | Agents; sessions per Agent with full UUID, readable name, creator, parent and depth | proxy |
| Session state | starting/working/idle/failed | proxy (created, delivery accepted, task watcher) |
| Edges and activity rows | per message: time, kind (send, reply, channel), sender and target (Agent and session), `in_reply_to` for replies, channel and instance for publish and delivery, text preview and full text, trace ID | proxy (the messages it forwarded, including replies, whose parts it read from kagent's `GetTask` and forwards verbatim, a reply's tool-call and tool-result data parts as text parts holding the same JSON; the visualizer uses the parts as recorded and joins their text for display only) |
| Queue badges | live count per session, retrying flag, held messages for the inspector | proxy |
| Caches | repo -> session and responder -> session | proxy |
| KV tables | key, value, last writer, time, per store; clears | proxy |
| Object boxes and incident reports | per session: object, direction (fetch or upload), state, claim-check time (`GET /ui/api/objects`) | proxy |
| Reviews box | repo, PR, session, text, time, trace ID | proxy (`pr-reviewer`'s replies to PR requests) |
| Denials | subject Agent and session, verb, primitive, object, reason, time, trace ID | proxy |
| Header and footer | policy mode per primitive, backend health, phase, build, Grafana base URL | proxy |

Traces and logs feed nothing on the page; they are reached through the Grafana links. "Recent traces" lists the proxy's own trace IDs.

## 9. Playwright testability

### 9.1 Test IDs

kagent's convention (`ui/playwright/README.md`): drive by `data-testid` (kebab case), assert on visible text. Every element below has a stable ID; dynamic parts use the full UUID or the store/key name, never a list index.

- Shell: `tab-pr`, `tab-incident`, `tab-system`, `connection-status`, `policy-badge-a2a|kv|channel|object`, `grafana-link`, `theme-toggle`, `footer-health-<proxy|controller|agentgateway|telemetry>`.
- Controls: the IDs in section 3 (`pr-new-pr-a`, `pr-new-pr-b`, `pr-forget-sessions`, `pr-clear-kv`, `inc-alert-gateway`, `inc-alert-503`, `inc-clear-kv`, `inc-forget-sessions`), the optional `probe-*` IDs in section 10, and `confirm-ok` on confirm popovers.
- Caches: `pr-cache-row-a`, `pr-cache-row-b` (text is the short ID or "(none yet)"); `inc-cache-row-<agent-name>`.
- Sessions: `agent-group-<agent-name>`, `session-card-<uuid>` with children `session-state`, `session-queue-count`, `session-handling`, `session-objects`, `object-box-<object-name>` (with `data-direction` = `fetch` or `upload` and `data-state`).
- Incident reports: `report-list`, `report-item-<object-name>` with `data-state`.
- Graph: `channel-row-<channel-instance-id>`, `channel-box-<channel-name>`, `edge-<kind>-<from-uuid>-<to-uuid>` with a `data-count` attribute.
- KV: `kv-table-<store>`, `kv-row-<store>-<key>` with `kv-value`, `kv-writer`.
- Reviews: `review-list`, `review-item-<repo>-<pr-number>`.
- Activity: `activity-list`, `activity-row` items with `data-kind` and `data-trace-id` attributes, filter chips `activity-filter-<kind>`.
- Denials: `denial-card` with `data-verb`, `data-object`, `data-subject`, and `denial-count`.
- Inspector: `session-inspector`, `inspector-uuid`, `inspector-open-kagent`, `inspector-trace-link`, `inspector-logs-link`.
- Added in phase 1 (A2A), PR view: `pr-view`; `pr-cache-row-<a|b>` is the element holding only the short ID (with `data-session-id`) or "(none yet)"; on a session card `session-creator`, `session-retrying` (the retrying dot), `session-queued` (`data-prs`), `session-handling` has `data-pr`, `session-queue-count` has `data-count`; `earlier-sessions`, `earlier-sessions-toggle`; `review-session`, `review-text`, `review-jump-latest`; activity rows also carry `data-status` and `data-message-id`, with `activity-preview`, `activity-loop-guard`, `activity-failed`, `activity-detail`, `activity-detail-sender`, `activity-detail-text`, `activity-new-count`; inspector `inspector-agent`, `inspector-creator`, `inspector-parent`, `inspector-state`, `inspector-queue` (`inspector-queue-item`), `inspector-turns` (`inspector-turn`); controls `demo-toast` (`data-trace-id`), `demo-error`, `control-tooltip` (`data-tip`). The `<repo>` in `review-item-<repo>-<pr-number>` and `pr-cache-row-<repo>` is lower case, as in §9.2 (`review-item-a-101`).
- System view (phase 0, foundations): `system-view`; panels `system-backends`, `system-agents`, `system-collab-objects`, `system-recent-traces`; `backend-<proxy|controller|agentgateway|telemetry>` (with `data-ok`); `agent-row-<agent-name>` (with `data-agent` = `namespace/name`) and its `agent-link`; `collab-object-<kvstore|channel|objectstore>-<name>`; `trace-row-<trace-id>` (with `data-trace-id`) and its `trace-link`; `footer-build` (phase and build).
- States: `empty-<panel>` (System view: `empty-agents`, `empty-collab-objects`, `empty-recent-traces`), `state-reconnecting`, `state-offline`, `state-telemetry-delayed`. `connection-status` carries `data-state` (`connecting`, `live`, `reconnecting`, `offline`).

### 9.2 Flows the e2e tests drive (real cluster, real Haiku)

They assert outcomes, not wording of model output.

1. **Phase 0 (foundations and spikes):** System view loads; all four `footer-health-*` read "ok"; the Agent list contains the demo Agents; at least one recent trace has a working Grafana link.
2. **Phase 1 (A2A), PR basic:** click `pr-new-pr-a`; `pr-cache-row-a` gets a short ID; one `session-card` appears and reaches idle; `review-item-a-101` appears. Click again; no new session card; `review-item-a-102` names the same session. PR numbers are the proxy's counters and keep counting across clicks and "Forget sessions", so on a cluster that has seen earlier clicks the test reads each number from the proxy's answer to the click instead of expecting 101 and 102.
3. **Phase 1, queueing:** click `pr-new-pr-a` three times fast; `session-queue-count` rises above 0 and returns to 0; three reviews arrive in PR order, all from one session.
4. **Phase 1, two repos:** A and B produce two sessions; `pr-forget-sessions` then a new A click produces a third.
5. **Phase 2 (KV):** seeded rows exist in `kv-table-pr-tips`; after a review, at least one key under the session's 8-character prefix exists; `pr-clear-kv` + `confirm-ok` empties the table.
6. **Phase 3 (channels), incident script:** `inc-alert-gateway` creates three listener cards and a responder session; an `incident/` row appears; delivery edges to all three listeners and a reply edge from each listener to the responder appear (one is `security-specialist`'s "not processing this message"), and a "reply to alert sender" row appears. `inc-alert-503` creates the edge row but no delivery edges, and a "dependent" row appears. `inc-clear-kv` empties the registry. `inc-alert-503` again reuses the cached session and produces delivery edges.
7. **Phase 4 (enforcement for A2A, KV and channels):** badges read "enforced"; the phase-3 flows still pass with no `denial-card`.
8. **Phase 5 (objects):** a repo A PR shows `object-box-*` (`data-direction=fetch`) for the objects its routing table names; a second PR on A fetches nothing new. The gateway alert produces `report-item-inc-<n>-kubernetes` reaching `data-state=uploaded`, and an `object-box-*` with `data-direction=upload` on the kubernetes specialist's card.
9. **Phase 6 (enforcement for object stores):** badges read "enforced" for Object; the phase-5 flows still pass with no `denial-card`.
10. **Every e2e test** fails on any browser console error, and checks that each `data-trace-id` it touched resolves in Grafana at least once per run.

Denials themselves are tested below the UI (architecture/test-strategy.md). The probe flows in section 10 are tested only if the probes are built.

### 9.3 Component tests (mocked backend)

Run without a cluster, against a mocked proxy (MSW, as kagent's UI does, opt-in only and labelled "Mock data" on the page):

- every empty, loading, reconnecting, offline, telemetry-delayed and proxy-restarted state in section 7;
- denial card text, ×n collapse and the identity-rejected tone;
- a failed-message row and edge;
- queue badge up and down, and the "Forget sessions" disabled-while-queued rule;
- the KV table's add, change, delete and clear rendering;
- loaded and uploaded object boxes in each state, and the incident reports panel;
- reply rows matched to their message by `in_reply_to`, and the reviews box auto-scroll and "Jump to latest";
- the graph with many sessions (for example 40 across both channels): no overlapping cards;
- dark and light screenshots of each view;
- reduced motion: no pulses are drawn.

## 10. Optional

These mirror the Optional section of [spec.md](spec.md). They are built only if time allows. Phases 4 (enforcement for A2A, KV and channels) and 6 (enforcement for object stores) stay fully implemented and tested either way; only showing a denial on screen on purpose is optional.

- **Policy probe buttons** (showing a denial on screen). With correct prompts no agent tries a forbidden action, so a denial needs a prompt. A "Policy probes" panel appears in each scenario view once the matching primitive is enforced. Each probe sends a real message, through the proxy, to an existing session asking it to try the forbidden call; the agent's reply comes back to the proxy like any other (`POST /ui/api/demo/probe`, [architecture/ui.md](architecture/ui.md)). Probes are disabled, with a tooltip, until the session they need exists.

  | Control | Test ID | Shown from | What it sends | Expected denial |
  | --- | --- | --- | --- | --- |
  | **Probe: specialist reads the registry** | `probe-specialist-kv` | phase 4 | A message to an existing `kubernetes-specialist` session asking it to `kv_get` from `incident-registry`. | KV `read` denied (specialists have no access). |
  | **Probe: specialist messages pr-reviewer** | `probe-specialist-a2a` | phase 4 | Asks a specialist session to `a2a_send` to `pr-reviewer`. | A2A `send` denied (`pr-reviewer` accepts messages from no Agent). |
  | **Probe: PR on restricted area (repo B)** | `probe-pr-restricted` | phase 6 | A repo B PR whose routing-table entry names an object `pr-reviewer` is not granted. | `object_fetch` denied; the review still lands, saying context was unavailable. |
  | **Probe: responder uploads a report** | `probe-responder-upload` | phase 6 | Asks the cached responder session to `object_upload` to `incident-reports`. | `object_upload` (`write`) denied (responders may only read). |

  If built, the e2e flows are: each probe produces a `denial-card` with the expected verb and object, and the target state is unchanged (no registry key written, no object uploaded).
- **The kagent UI extension:** caller cards in the kagent chat, showing who sent each collab message and which message a reply answers. It may reuse the visualizer's components.
- **The 2-minute recorded version:** a screen recording of a good run, kept as the live-demo backup. Supported by a presenter mode (`P` key: hides the activity strip, labels 15 px) and URL state for the selected session (`?session=<uuid>`).
- **"Read by" tags on KV rows:** a brief "read by 8e3f…" tag when an agent reads a key.
- **Download confirmation on loaded-object boxes:** turning a "claim check issued" box solid once the download is confirmed, if a simple signal exists.
- **Restricting access to the EC2 demo** later, if wanted.

## 11. Open items

- Demo names (Agents, Channels, stores, objects) follow the [glossary](glossary.md). Objects in `pr-context`: `repo-a-snapshot`, `repo-a-architecture`, `repo-b-snapshot`, `repo-b-architecture`, `coding-standards`. Objects in `incident-reports`: `<incident_id>-<specialty>`.

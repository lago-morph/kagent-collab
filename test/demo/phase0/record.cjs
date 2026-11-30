// Records the phase 0 (foundations) demo video: Playwright drives Chromium
// through the visualizer (/ui), the kagent UI (through kagent-front) and
// Grafana on the live cluster, records one 1280x720 video, and writes the
// subtitles (.srt) from the times each step actually happened.
//
// Run with `make demo-video PHASE=0` (hack/demo-video.sh): it runs this in the
// pinned Playwright image with NODE_PATH=ui/node_modules, then burns the
// subtitles in with a pinned ffmpeg image.
//
// Every screen is the real UI; the only additions are an orange outline on
// the element a step talks about. The script never reads the owner token: the
// request goes through the proxy's external entry (no token needed on the
// laptop), and the kagent UI is reached through kagent-front.
const { chromium, expect } = require("@playwright/test");
const { randomUUID } = require("node:crypto");
const fs = require("node:fs");
const path = require("node:path");

const PROXY = "http://localhost:8090";
const KAGENT_UI = "http://localhost:8082";
const OUT = process.argv[2] || path.join(__dirname, "..", "out");
const SIZE = { width: 1280, height: 720 };
const PROMPT = "Call the collab_whoami tool.";

const cues = [];
let t0 = 0;
const now = () => Date.now() - t0;
/** Start a subtitle; it ends when the next one starts (or at the end). */
function say(text) {
  if (cues.length && cues[cues.length - 1].end === undefined) cues[cues.length - 1].end = now();
  cues.push({ start: now(), text });
  console.log(`${(now() / 1000).toFixed(1)}s  ${text.replace(/\n/g, " / ")}`);
}
const pause = (page, ms) => page.waitForTimeout(ms);

async function mark(locator) {
  await locator.evaluate((el) => {
    el.dataset.demoOutline = el.style.outline;
    el.style.outline = "3px solid #f59e0b";
    el.style.outlineOffset = "3px";
    el.style.borderRadius = el.style.borderRadius || "6px";
  });
}
async function unmark(locator) {
  await locator.evaluate((el) => {
    el.style.outline = el.dataset.demoOutline || "";
    el.style.outlineOffset = "";
  });
}
async function scrollTo(locator, block = "center") {
  await locator.evaluate((el, b) => el.scrollIntoView({ behavior: "smooth", block: b }), block);
  await locator.page().waitForTimeout(900);
}

function srtTime(ms) {
  const h = Math.floor(ms / 3600000), m = Math.floor(ms / 60000) % 60, s = Math.floor(ms / 1000) % 60;
  const p = (n, w = 2) => String(n).padStart(w, "0");
  return `${p(h)}:${p(m)}:${p(s)},${p(Math.floor(ms % 1000), 3)}`;
}

(async () => {
  fs.mkdirSync(OUT, { recursive: true });
  const browser = await chromium.launch();
  const ctx = await browser.newContext({
    viewport: SIZE,
    deviceScaleFactor: 1,
    colorScheme: "dark",
    recordVideo: { dir: OUT, size: SIZE },
  });
  const page = await ctx.newPage();
  t0 = Date.now();

  // 1. The System view.
  await page.goto(`${PROXY}/ui/`);
  await expect(page).toHaveURL(/\/ui\/system$/);
  await expect(page.getByTestId("connection-status")).toHaveAttribute("data-state", "live");
  say("Phase 0 (foundations) demo.\nThe visualizer at /ui: the System view, kept live by the proxy");
  await pause(page, 4000);
  const backends = page.getByTestId("system-backends");
  await mark(backends);
  say("Every backend is healthy: the proxy, the kagent controller,\nagentgateway and telemetry (collector, Grafana)");
  await pause(page, 4500);
  await unmark(backends);
  const agents = page.getByTestId("system-agents");
  await mark(agents);
  say("The test Agents echo-a and echo-b, read from kagent,\neach with its session count and a link to the kagent UI");
  await pause(page, 4500);
  await unmark(agents);

  // 2. A request through the proxy's external entry; its trace row appears live.
  const traces = page.getByTestId("system-recent-traces");
  say(`A request now enters through the proxy's external entry:\nPOST /agents/kagent/echo-a  "${PROMPT}"`);
  await pause(page, 2500);
  const res = await ctx.request.post(`${PROXY}/agents/kagent/echo-a`, {
    data: {
      jsonrpc: "2.0",
      id: 1,
      method: "SendMessage",
      params: { message: { messageId: randomUUID(), role: "ROLE_USER", parts: [{ text: PROMPT }] } },
    },
  });
  if (res.status() !== 200) throw new Error(`external entry: HTTP ${res.status()}`);
  const msg = (await res.json()).result.message;
  const sessionId = msg.contextId;
  const messageId = msg.metadata["collab.message_id"];
  const { traceId } = await (await ctx.request.get(`${PROXY}/ui/api/messages/${messageId}`)).json();
  const readable = `echo-a-${messageId.slice(0, 8)}`;
  const row = page.getByTestId(`trace-row-${traceId}`);
  await expect(row).toBeVisible();
  await mark(row);
  say(`Its trace row appears at once, pushed over SSE without a reload\n(trace ${traceId.slice(0, 8)}…)`);
  // Wait for the turn to end (the session goes idle with this trace).
  await expect
    .poll(async () => {
      const snap = await (await ctx.request.get(`${PROXY}/ui/api/snapshot`)).json();
      const s = snap.sessions.find((x) => x.id === sessionId);
      return s ? `${s.state} ${s.lastTraceId}` : "missing";
    }, { timeout: 90_000, intervals: [500] })
    .toBe(`idle ${traceId}`);
  await pause(page, 2500);
  await unmark(row);
  const traceHref = await row.getByTestId("trace-link").getAttribute("href");

  // 3. The kagent UI: the session in the sidebar, the tool call and the reply.
  const agentLink = page.getByTestId("agent-row-echo-a").getByTestId("agent-link");
  await mark(agentLink);
  say("The turn is done. Next, echo-a's link to the kagent UI");
  await pause(page, 2500);
  await page.goto(await agentLink.getAttribute("href"));
  const entry = page.getByTestId("chat-sessions-list").getByTestId(`chat-session-${sessionId}`);
  await expect(entry).toBeVisible();
  await expect(entry).toContainText(readable);
  await pause(page, 800);
  await mark(entry);
  say(`The kagent UI, through kagent-front. The session the proxy created\nis in the sidebar as ${readable} (the first 8 characters of the message ID)`);
  await pause(page, 5000);
  await entry.click();
  await expect(page).toHaveURL(new RegExp(`/agents/${sessionId}/chat`));
  const userMsg = page.getByText(PROMPT, { exact: true }).first();
  await expect(userMsg).toBeVisible({ timeout: 30_000 });
  await scrollTo(userMsg, "start");
  say(`The chat: the message "${PROMPT}",\nthen echo-a's call to the collab_whoami tool`);
  await pause(page, 4500);
  const toolCard = page.getByText("collab_whoami", { exact: true }).last();
  await scrollTo(toolCard, "start");
  say(`collab_whoami returns echo-a's own identity: Agent kagent/echo-a, its uid,\nits labels, and its own session ${sessionId.slice(0, 8)}…`);
  await pause(page, 6000);
  await page.mouse.move(850, 400);
  await page.mouse.wheel(0, 2000);
  await pause(page, 1000);
  say("echo-a's reply: the model restates the same identity as JSON\n(its own text, shown verbatim)");
  await pause(page, 4500);

  // 4. Grafana: one trace from the trace row's link.
  await page.goto(`${PROXY}/ui/system`);
  await expect(page.getByTestId("connection-status")).toHaveAttribute("data-state", "live");
  const row2 = page.getByTestId(`trace-row-${traceId}`);
  const link2 = row2.getByTestId("trace-link");
  await mark(link2);
  say("Back in the visualizer, the trace row's link opens the trace in Grafana");
  await pause(page, 3000);
  await page.goto(traceHref);
  await expect(page.getByText(traceId, { exact: true }).first()).toBeVisible({ timeout: 45_000 });
  const collapse = page.getByRole("button", { name: /collapse query row/i }).first();
  if (await collapse.isVisible().catch(() => false)) await collapse.click();
  await page.mouse.move(1000, 150);
  await pause(page, 1000);
  say("One trace in Tempo: the proxy's root span POST /agents/kagent/echo-a,\nthen the kagent controller and the echo-a runtime");
  await pause(page, 5000);
  const exec = page.getByText(/^execute_tool collab_whoami/).first();
  await scrollTo(exec);
  await mark(exec);
  say("In the echo-a runtime: the model call (generate_content claude-haiku-4-5)\nand the tool call execute_tool collab_whoami");
  await pause(page, 4500);
  await unmark(exec);
  const span = page.getByText("mcp.tool/collab_whoami", { exact: true }).first();
  await scrollTo(span);
  await mark(span);
  say("Down to the same call served by the proxy's MCP layer:\nmcp.tool/collab_whoami, in the same trace");
  await pause(page, 4500);
  await unmark(span);
  await span.click();
  await pause(page, 1200);
  await scrollTo(span, "start");
  say("Its attributes carry the caller's session and Agent,\nset by the proxy from the request");
  await pause(page, 6000);

  // 5. Logs: the footer link to the proxy's logs in Loki.
  await page.goto(`${PROXY}/ui/system`);
  const footer = page.getByTestId("footer-health-proxy");
  await expect(footer).toHaveText("proxy ok");
  await mark(footer);
  say("Each footer item links to that component's logs in Loki");
  await pause(page, 3000);
  await page.goto(await footer.getAttribute("href"));
  await expect(page.getByText(/collab\./).first()).toBeVisible({ timeout: 45_000 });
  await pause(page, 1500);
  await page.mouse.move(900, 450);
  await page.mouse.wheel(0, 560);
  await pause(page, 1200);
  // Say what the newest line is only if it is on screen: this turn's end.
  const ours = (await page.getByText(`"${traceId}"`).first().isVisible().catch(() => false))
    && (await page.getByText('"collab.turn.ended"').first().isVisible().catch(() => false));
  say(ours
    ? `The proxy's newest log line, collected centrally in Loki: collab.turn.ended\nfor this message, with the same trace_id ${traceId.slice(0, 8)}…`
    : "The proxy's own log lines (structured JSON), collected centrally in Loki");
  await pause(page, 5500);
  say("Phase 0 (foundations): a session calls collab_whoami and sees its own Agent\nand session, the trace shows in Grafana, and /ui loads");
  await pause(page, 5000);
  cues[cues.length - 1].end = now();

  const video = page.video();
  await ctx.close();
  await browser.close();
  const raw = await video.path();
  fs.renameSync(raw, path.join(OUT, "raw.webm"));
  const srt = cues.map((c, i) => `${i + 1}\n${srtTime(c.start)} --> ${srtTime(c.end)}\n${c.text}\n`).join("\n");
  fs.writeFileSync(path.join(OUT, "phase-0-demo.srt"), srt);
  fs.writeFileSync(path.join(OUT, "run.json"), JSON.stringify({ sessionId, messageId, traceId, readable, cues }, null, 2));
  console.log(`done: ${path.join(OUT, "raw.webm")} (${(now() / 1000).toFixed(1)} s)`);
})().catch((e) => {
  console.error(e);
  process.exit(1);
});

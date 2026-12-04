// ui-e2e: P0/system-view (plans/phase-0.md T15, ui-spec 9.2 item 1,
// test-strategy.md phase 0 list): /ui/system loads; the four footer-health-*
// read ok (and their Loki log links return lines); the Agent list contains
// echo-a and echo-b; a recent trace from an external-entry request (the
// phase 0 demo action, decision 8) has a Grafana link that resolves.
import path from "node:path";
import {
  expect,
  health,
  KAGENT_UI_URL,
  lokiExprOf,
  lokiLineCount,
  openSystemView,
  sendExternal,
  SHOT_DIR,
  test,
  waitTraceInTempo,
  waitTurnDone,
} from "../lib/live";

const FOOTER_ITEMS = ["proxy", "controller", "agentgateway", "telemetry"] as const;
const AGENTS = ["echo-a", "echo-b"] as const;

test("ui-e2e: P0/system-view", async ({ page, request, browser }) => {
  const h = await health(request);
  expect(h.ok, `health: ${JSON.stringify(h.checks)}`).toBe(true);
  const grafana = h.grafanaBaseUrl.replace(/\/+$/, "");
  expect(grafana, "health.grafanaBaseUrl").toMatch(/^https?:\/\//);

  await openSystemView(page);

  // Footer: four items, each "<item> ok", data-ok=true, linking to its pod logs in Loki.
  for (const item of FOOTER_ITEMS) {
    const f = page.getByTestId(`footer-health-${item}`);
    await expect(f).toHaveText(`${item} ok`);
    await expect(f).toHaveAttribute("data-ok", "true");
    const href = await f.getAttribute("href");
    expect(href, `footer-health-${item} href`).toMatch(new RegExp(`^${grafana}/explore\\?left=`));
    const expr = lokiExprOf(href!);
    expect(await lokiLineCount(request, grafana, expr), `Loki lines for ${item}: ${expr}`).toBeGreaterThan(0);
  }

  // The Agent list: echo-a and echo-b, linking to their kagent UI pages.
  for (const name of AGENTS) {
    const row = page.getByTestId(`agent-row-${name}`);
    await expect(row).toHaveAttribute("data-agent", `kagent/${name}`);
    await expect(row.getByTestId("agent-link")).toHaveAttribute("href", `${KAGENT_UI_URL}/agents/kagent/${name}`);
  }

  // The demo action: one external-entry request to echo-a. Its trace row must
  // appear live (over SSE, no reload) with a Grafana link to that trace.
  const sent = await sendExternal(request, "kagent/echo-a", "Call the collab_whoami tool.");
  const row = page.getByTestId(`trace-row-${sent.traceId}`);
  await expect(row).toHaveAttribute("data-trace-id", sent.traceId);
  await expect(row).toContainText("POST /agents/kagent/echo-a");
  const link = row.getByTestId("trace-link");
  await expect(link).toHaveText(/Trace/);
  const traceHref = await link.getAttribute("href");
  expect(traceHref, "trace-link href").toMatch(new RegExp(`^${grafana}/explore\\?left=`));
  const left = JSON.parse(new URL(traceHref!).searchParams.get("left")!);
  expect(left.datasource).toBe("tempo");
  expect(left.queries[0].query).toBe(sent.traceId);

  // The turn ends and the trace reaches Tempo; then the link resolves in a browser:
  // Grafana's trace view shows this trace ID and the proxy's root span.
  await waitTurnDone(request, sent.sessionId, sent.traceId);
  await waitTraceInTempo(request, grafana, sent.traceId);
  const g = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  try {
    const gp = await g.newPage();
    await gp.goto(traceHref!);
    await expect(gp.getByText(sent.traceId, { exact: true }).first()).toBeVisible({ timeout: 45_000 });
    await expect(gp.getByText("POST /agents/kagent/echo-a").first()).toBeVisible();
    await expect(gp.getByText(/kagent\/kagent-collab/).first()).toBeVisible();
  } finally {
    await g.close();
  }

  // Back on the visualizer: still live, the row still there; keep a screenshot.
  await expect(page.getByTestId("connection-status")).toHaveAttribute("data-state", "live");
  await expect(row).toBeVisible();
  await page.screenshot({ path: path.join(SHOT_DIR, "system-view.png"), fullPage: true });
});

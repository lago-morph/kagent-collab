// Shared helpers for the ui-e2e tests: base URLs, the console-error guard,
// the proxy's external entry, and Grafana (Tempo, Loki) lookups.
import { expect, test as base, type APIRequestContext, type Page } from "@playwright/test";
import { randomUUID } from "node:crypto";
import path from "node:path";

/** The visualizer and the proxy's external entry (port-forward of Service kagent-collab). */
export const PROXY_URL = (process.env.UI_E2E_PROXY_URL ?? "http://localhost:8090").replace(/\/+$/, "");
/** The kagent UI through kagent-front (the trusted-proxy front). */
export const KAGENT_UI_URL = (process.env.UI_E2E_KAGENT_UI_URL ?? "http://localhost:8082").replace(/\/+$/, "");
/** Screenshots kept after a passing run (gitignored); people-facing copies go to ai/demos/. */
export const SHOT_DIR = path.join(__dirname, "..", "out", "shots");

/**
 * Every page a test opens on the visualizer or the kagent UI fails the test on
 * a browser console error or an uncaught page error (ui-spec 9.2 item 10).
 * Grafana pages are opened in their own context without the guard: Grafana
 * logs its own plugin-link errors there, which are not ours to fix.
 */
export const test = base.extend<{ consoleErrors: string[] }>({
  consoleErrors: [
    async ({ page }, use) => {
      const errors: string[] = [];
      page.on("console", (m) => {
        if (m.type() === "error") errors.push(`console: ${m.text()} (${m.location().url})`);
      });
      page.on("pageerror", (e) => errors.push(`pageerror: ${e.message}`));
      await use(errors);
      expect(errors, "browser console errors").toEqual([]);
    },
    { auto: true },
  ],
});
export { expect };

export interface Health {
  ok: boolean;
  grafanaBaseUrl: string;
  checks: Record<string, { ok: boolean }>;
}

export async function health(request: APIRequestContext): Promise<Health> {
  const res = await request.get(`${PROXY_URL}/ui/api/health`);
  expect(res.status(), "/ui/api/health").toBe(200);
  return (await res.json()) as Health;
}

export interface ExternalSend {
  sessionId: string;
  taskId: string;
  messageId: string;
  traceId: string;
}

/**
 * One message through the proxy's external entry (the phase 0 demo action,
 * plans/phase-0.md decision 8): POST /agents/<ns>/<name> SendMessage. The proxy
 * creates the session; its trace ID comes from /ui/api/messages/<id>.
 */
export async function sendExternal(request: APIRequestContext, agent: string, text: string): Promise<ExternalSend> {
  const [ns, name] = agent.split("/");
  const res = await request.post(`${PROXY_URL}/agents/${ns}/${name}`, {
    data: {
      jsonrpc: "2.0",
      id: 1,
      method: "SendMessage",
      params: { message: { messageId: randomUUID(), role: "ROLE_USER", parts: [{ text }] } },
    },
  });
  expect(res.status(), "external entry status").toBe(200);
  const body = await res.json();
  expect(body.error, `external entry error: ${JSON.stringify(body.error)}`).toBeUndefined();
  const msg = body.result.message;
  const messageId: string = msg.metadata["collab.message_id"];
  expect(messageId, "collab.message_id").toMatch(/^[0-9a-f-]{36}$/);
  const rec = await request.get(`${PROXY_URL}/ui/api/messages/${messageId}`);
  expect(rec.status(), "/ui/api/messages/<id>").toBe(200);
  const { traceId } = (await rec.json()) as { traceId: string };
  expect(traceId, "trace ID of the external-entry request").toMatch(/^[0-9a-f]{32}$/);
  return { sessionId: msg.contextId, taskId: msg.taskId, messageId, traceId };
}

/** Wait until the proxy's live view shows the session idle again after its turn. */
export async function waitTurnDone(request: APIRequestContext, sessionId: string, traceId: string) {
  await expect
    .poll(
      async () => {
        const snap = await (await request.get(`${PROXY_URL}/ui/api/snapshot`)).json();
        const s = (snap.sessions as { id: string; state: string; lastTraceId: string }[]).find((x) => x.id === sessionId);
        return s ? `${s.state} ${s.lastTraceId}` : "missing";
      },
      { message: `session ${sessionId} finishes its turn`, timeout: 90_000, intervals: [1_000] },
    )
    .toBe(`idle ${traceId}`);
}

/** Wait until Tempo (through Grafana's datasource proxy) has the trace. */
export async function waitTraceInTempo(request: APIRequestContext, grafana: string, traceId: string) {
  await expect
    .poll(async () => (await request.get(`${grafana}/api/datasources/proxy/uid/tempo/api/traces/${traceId}`)).status(), {
      message: `trace ${traceId} in Tempo`,
      timeout: 60_000,
      intervals: [1_000],
    })
    .toBe(200);
}

/** The LogQL expression in a Grafana explore link (`left={datasource: loki, queries: [{expr}]}`). */
export function lokiExprOf(href: string): string {
  const left = JSON.parse(new URL(href).searchParams.get("left") ?? "{}");
  expect(left.datasource, `datasource of ${href}`).toBe("loki");
  return left.queries[0].expr as string;
}

/** Number of log lines Loki returns for an expression over the last hour. */
export async function lokiLineCount(request: APIRequestContext, grafana: string, expr: string): Promise<number> {
  const res = await request.get(`${grafana}/api/datasources/proxy/uid/loki/loki/api/v1/query_range`, {
    params: { query: expr, limit: "20", since: "1h" },
  });
  expect(res.status(), `Loki query ${expr}`).toBe(200);
  const body = await res.json();
  return (body.data.result as { values: unknown[] }[]).reduce((n, s) => n + s.values.length, 0);
}

// Opens /ui/system directly: /ui/ lands on the System view only in phase 0
// (foundations); from phase 1 (A2A) it lands on the PR tab (ui/src/App.tsx), and
// this phase 0 test also runs on later phases' clusters.
export async function openSystemView(page: Page) {
  await page.goto(`${PROXY_URL}/ui/system`);
  await expect(page).toHaveURL(/\/ui\/system$/);
  await expect(page.getByTestId("system-view")).toBeVisible();
  await expect(page.getByTestId("connection-status")).toHaveAttribute("data-state", "live");
}

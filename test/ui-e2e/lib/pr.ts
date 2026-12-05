// Helpers for the phase 1 (A2A) PR review view (ui-spec §3, §9.1, §9.2 flows
// 2 to 4): open /ui/pr, press the demo controls and read the proxy's answer,
// find the session cards, and check that every trace a test touched resolves
// in Grafana.
import type { APIRequestContext, Browser, Locator, Page } from "@playwright/test";
import { expect, health, PROXY_URL, waitTraceInTempo } from "./live";

export type Repo = "A" | "B";

/** POST /ui/api/demo/pr answer (ui/src/api/types.ts DemoPrResponse). */
export interface DemoPr {
  actionId: string;
  traceId: string;
  messageId: string;
  repo: Repo;
  pr: number;
  sessionId: string;
  created: boolean;
  queued: boolean;
  queuePosition: number;
}

/** Real Haiku behind every review: a review can take a while, more with a queue in front. */
export const REVIEW_TIMEOUT = 150_000;

export async function openPrView(page: Page) {
  await page.goto(`${PROXY_URL}/ui/pr`);
  await expect(page.getByTestId("connection-status")).toHaveAttribute("data-state", "live");
  await expect(page.getByTestId("pr-new-pr-a")).toBeVisible();
}

/**
 * Presses "New PR on repo <repo>" and returns the proxy's 202 answer. The
 * button is disabled while its own POST is in flight, so back-to-back calls
 * are as fast as a person can click (the first waits for CreateSession).
 */
export async function clickNewPr(page: Page, repo: Repo): Promise<DemoPr> {
  const [res] = await Promise.all([
    page.waitForResponse((r) => r.url().endsWith("/ui/api/demo/pr") && r.request().method() === "POST"),
    page.getByTestId(`pr-new-pr-${repo.toLowerCase()}`).click(),
  ]);
  expect(res.status(), `POST /ui/api/demo/pr (repo ${repo})`).toBe(202);
  const body = (await res.json()) as DemoPr;
  expect(body.repo).toBe(repo);
  expect(body.sessionId, "sessionId").toMatch(/^[0-9a-f-]{36}$/);
  expect(body.traceId, "traceId").toMatch(/^[0-9a-f]{32}$/);
  expect(body.pr, "PR number").toBeGreaterThan(0);
  return body;
}

/**
 * Presses "Forget sessions" (enabled once no PR session has a queue) and waits
 * until both cache rows read "(none yet)". The forgotten cards move under
 * earlier-sessions, collapsed.
 */
export async function forgetPrSessions(page: Page) {
  const forget = page.getByTestId("pr-forget-sessions");
  await expect(forget, "Forget sessions enabled (no PR queue busy)").toBeEnabled({ timeout: REVIEW_TIMEOUT });
  const [res] = await Promise.all([
    page.waitForResponse((r) => r.url().endsWith("/ui/api/demo/forget-sessions") && r.request().method() === "POST"),
    forget.click(),
  ]);
  expect(res.status(), "POST /ui/api/demo/forget-sessions").toBe(200);
  for (const repo of ["a", "b"]) {
    await expect(page.getByTestId(`pr-cache-row-${repo}`)).toHaveText("(none yet)");
    await expect(page.getByTestId(`pr-cache-row-${repo}`)).toHaveAttribute("data-session-id", "");
  }
}

/** The pr-reviewer Agent group (ui-spec §4.1). */
export const prGroup = (page: Page) => page.getByTestId("agent-group-pr-reviewer");

/**
 * The session cards in the group. Forgotten cards are only in the DOM after
 * earlier-sessions-toggle is clicked, so until then these are the current ones.
 */
export const sessionCards = (page: Page): Locator => prGroup(page).locator('[data-testid^="session-card-"]');

export const sessionCard = (page: Page, id: string) => prGroup(page).getByTestId(`session-card-${id}`);

export const reviewItem = (page: Page, repo: Repo, pr: number) =>
  page.getByTestId(`review-item-${repo.toLowerCase()}-${pr}`);

/** The short session ID the UI shows (ui/src/api/envelope.ts shortId): the glossary's short_id, the last 8 hex characters. */
export const shortId = (id: string) => id.replaceAll("-", "").slice(-8);

/**
 * Waits for the review of a click: it names the click's session and carries
 * the click's trace (one trace per click), with a Grafana trace link, which
 * it returns.
 */
export async function expectReview(page: Page, click: DemoPr, grafana: string): Promise<string> {
  const item = reviewItem(page, click.repo, click.pr);
  await expect(item, `review of repo ${click.repo} PR #${click.pr}`).toBeVisible({ timeout: REVIEW_TIMEOUT });
  await expect(item).toHaveAttribute("data-session-id", click.sessionId);
  await expect(item).toHaveAttribute("data-trace-id", click.traceId);
  await expect(item.getByTestId("review-session")).toHaveText(shortId(click.sessionId));
  const link = item.getByTestId("trace-link");
  await expect(link).toHaveText("Trace");
  const href = await link.getAttribute("href");
  expect(href, "review trace-link href").toMatch(new RegExp(`^${grafana}/explore\\?left=`));
  const left = JSON.parse(new URL(href!).searchParams.get("left")!);
  expect(left.datasource).toBe("tempo");
  expect(left.queries[0].query).toBe(click.traceId);
  return href!;
}

/** The newest demo toast names the click's trace (ui-spec §3: toast with the trace ID). */
export async function expectToast(page: Page, click: DemoPr) {
  await expect(page.locator(`[data-testid="demo-toast"][data-trace-id="${click.traceId}"]`)).toHaveCount(1);
}

export async function grafanaBase(request: APIRequestContext): Promise<string> {
  const h = await health(request);
  expect(h.ok, `health: ${JSON.stringify(h.checks)}`).toBe(true);
  const grafana = h.grafanaBaseUrl.replace(/\/+$/, "");
  expect(grafana, "health.grafanaBaseUrl").toMatch(/^https?:\/\//);
  return grafana;
}

// Trace IDs already resolved in this run (one worker; a retry gets a fresh
// worker and checks again), and whether a trace link was opened in Grafana's
// UI yet. ui-spec §9.2 item 10: each data-trace-id a test touched resolves in
// Grafana at least once per run.
const resolved = new Set<string>();
let openedInGrafana = false;

/**
 * Checks that every trace a test touched (trace ID -> the UI's Grafana trace
 * link) resolves in Grafana: through Grafana's Tempo datasource for each, and
 * the first time in a run also by opening the link in a browser and finding
 * the trace and the demo action's root span.
 */
export async function expectTracesInGrafana(
  request: APIRequestContext,
  browser: Browser,
  grafana: string,
  traces: Map<string, string>,
) {
  const todo = [...traces.keys()].filter((id) => !resolved.has(id));
  for (const id of todo) {
    await waitTraceInTempo(request, grafana, id);
    resolved.add(id);
  }
  if (openedInGrafana || todo.length === 0) return;
  const id = todo[0];
  const g = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  try {
    const gp = await g.newPage();
    await gp.goto(traces.get(id)!);
    await expect(gp.getByText(id, { exact: true }).first()).toBeVisible({ timeout: 45_000 });
    await expect(gp.getByText("demo.action/pr").first()).toBeVisible();
    openedInGrafana = true;
  } finally {
    await g.close();
  }
}

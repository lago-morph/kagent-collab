// ui-component (Playwright, Chrome, mocked backend through vite preview):
// the PR script of phase 1 (A2A) from the fixtures. The test plays the
// proxy: each button press is answered like POST /ui/api/demo/pr and the
// events the proxy would emit are pushed on the open stream. Covers the
// cache filling, the queue count going up and down, three reviews in PR
// order from one session, Forget sessions and a third session, the
// inspector, a row's full text; plus dark and light screenshots.
import { expect, test, type Page } from "@playwright/test";
import { shortId } from "../../src/api/envelope";
import type { DemoPrResponse, Edge } from "../../src/api/types";
import { EPOCH, healthOk } from "../fixtures";
import {
  busySnapshot,
  caches,
  ev,
  phase1Snapshot,
  prReply,
  prResponse,
  prReview,
  prSend,
  prSession,
  prTurn,
  S_A,
  S_A2,
  S_B,
  TRACE,
  type ScriptEvent,
} from "../prFixtures";
import { MockProxy, watchConsole } from "./mockProxy";

const created = { A: "2026-11-30T17:04:01.000Z", B: "2026-11-30T17:04:30.000Z", A2: "2026-11-30T17:05:00.000Z" };

/** The proxy side of the PR script: PR numbers, the repo cache, and the events each step emits. */
class PrProxy {
  next: Record<"A" | "B", number> = { A: 101, B: 201 };
  cache: Record<"A" | "B", string | null> = { A: null, B: null };
  queue: Record<string, number> = {};
  /** The repo session to create next, per repo. */
  fresh: Record<"A" | "B", string[]> = { A: [S_A, S_A2], B: [S_B] };

  constructor(private mock: MockProxy) {
    mock.onPost = (path, body) => {
      if (path === "/demo/forget-sessions") {
        this.cache = { A: null, B: null };
        this.push([ev("caches", caches(null, null))]);
        return { status: 200, json: { caches: caches(null, null) } };
      }
      return { status: 202, json: this.newPr((body as { repo: "A" | "B" }).repo) };
    };
  }

  push(events: ScriptEvent[]) {
    this.mock.push(EPOCH, events);
  }

  session(id: string, repo: string, over: Parameters<typeof prSession>[2] = {}) {
    const createdAt = id === S_A ? created.A : id === S_B ? created.B : created.A2;
    return prSession(id, repo, { createdAt, ...over });
  }

  newPr(repo: "A" | "B"): DemoPrResponse {
    const pr = this.next[repo]++;
    let id = this.cache[repo];
    if (!id) {
      id = this.fresh[repo].shift()!;
      this.cache[repo] = id;
      this.queue[id] = 0;
      this.push([
        ev("session", this.session(id, repo, { state: "starting" })),
        ev("edge", prSend(id, repo, pr)),
        ev("caches", caches(this.cache.A, this.cache.B)),
      ]);
      this.mock.messages[`m${pr}`] = {
        id: `m${pr}`,
        text: `[collab] from agent=external session=- kind=send message=m${pr}\n\n${prSend(id, repo, pr).preview}`,
        traceId: TRACE(pr),
      };
      return prResponse({ repo, pr, sessionId: id, created: true, messageId: `m${pr}`, traceId: TRACE(pr) });
    }
    const position = ++this.queue[id];
    this.push([
      ev("edge", prSend(id, repo, pr, { attempts: 1 })),
      ev("session", this.session(id, repo, { state: "working", queueDepth: position, retrying: true })),
    ]);
    return prResponse({
      repo,
      pr,
      sessionId: id,
      messageId: `m${pr}`,
      traceId: TRACE(pr),
      queued: true,
      queuePosition: position,
    });
  }

  /** The first delivery is accepted: the session starts working. */
  start(id: string, repo: string, pr: number) {
    this.push([
      ev("edge", prSend(id, repo, pr, { status: "delivered" })),
      ev("session", this.session(id, repo, { state: "working", queueDepth: this.queue[id] })),
      ev("turn", prTurn(id, pr, false)),
    ]);
  }

  /** The turn for `pr` ends: reply, review, and the next queued PR (if any) is delivered. */
  finish(id: string, repo: "A" | "B", pr: number) {
    const events: ScriptEvent[] = [
      ev("turn", prTurn(id, pr, true)),
      ev("edge", prReply(id, repo, pr)),
      ev("review", prReview(id, repo, pr)),
    ];
    if (this.queue[id] > 0) {
      this.queue[id]--;
      events.push(
        ev("edge", prSend(id, repo, pr + 1, { status: "delivered", attempts: 1 }) as Edge),
        ev("session", this.session(id, repo, { state: "working", queueDepth: this.queue[id] })),
        ev("turn", prTurn(id, pr + 1, false)),
      );
    } else {
      events.push(ev("session", this.session(id, repo, { state: "idle" })));
    }
    this.push(events);
  }
}

async function setup(page: Page, snapshot = phase1Snapshot()) {
  const errors = watchConsole(page);
  const mock = new MockProxy(page);
  mock.health = healthOk();
  mock.snapshots = [snapshot];
  mock.live = true;
  mock.seq = snapshot.seq;
  await mock.install();
  return { mock, errors };
}

test.describe("ui-component: PR view", () => {
  test("the PR script: cache fills, queue up and down, three reviews in order, forget, a third session", async ({
    page,
  }) => {
    const { mock, errors } = await setup(page);
    const proxy = new PrProxy(mock);
    await page.goto("/ui/");
    await expect(page).toHaveURL(/\/ui\/pr$/);
    await expect(page.getByTestId("connection-status")).toHaveText("Live");
    await expect.poll(() => mock.openStreams).toBeGreaterThan(0);
    await expect(page.getByTestId("policy-badge-a2a")).toHaveText("A2A: open");
    await expect(page.getByTestId("empty-sessions")).toBeVisible();
    await expect(page.getByTestId("pr-cache-row-a")).toHaveText("(none yet)");

    // First click on A: a new session, the cache fills, the toast names the trace.
    await page.getByTestId("pr-new-pr-a").click();
    const cardA = page.getByTestId(`session-card-${S_A}`);
    await expect(page.getByTestId("pr-cache-row-a")).toHaveText(shortId(S_A));
    await expect(cardA.getByTestId("session-state")).toHaveText("starting");
    await expect(page.getByTestId("demo-toast").last()).toContainText(`Sent PR #101 to new session ${shortId(S_A)}`);
    await expect(page.getByTestId("demo-toast").last()).toHaveAttribute("data-trace-id", TRACE(101));
    proxy.start(S_A, "A", 101);
    await expect(cardA.getByTestId("session-state")).toHaveText("working");
    await expect(cardA.getByTestId("session-handling")).toHaveText("handling: PR #101");

    // Two more clicks while it works: they queue, the count goes up.
    await page.getByTestId("pr-new-pr-a").click();
    await expect(page.getByTestId("demo-toast").last()).toContainText("Sent PR #102 to 2e3f4a5b, queued 1");
    await page.getByTestId("pr-new-pr-a").click();
    await expect(page.getByTestId("demo-toast").last()).toContainText("queued 2");
    await expect(cardA.getByTestId("session-queue-count")).toHaveText("q 2");
    await expect(cardA.getByTestId("session-retrying")).toBeVisible();
    await expect(cardA.getByTestId("session-queued")).toHaveText("queued: #102, #103");
    await expect(page.getByTestId("pr-forget-sessions")).toBeDisabled();

    // Each turn ends: a review, the count goes down, the next PR is handled.
    proxy.finish(S_A, "A", 101);
    await expect(page.getByTestId("review-item-a-101")).toContainText("Reviewed PR #101 in repo A.");
    await expect(cardA.getByTestId("session-queue-count")).toHaveText("q 1");
    await expect(cardA.getByTestId("session-handling")).toHaveText("handling: PR #102");
    proxy.finish(S_A, "A", 102);
    await expect(cardA.getByTestId("session-queue-count")).toHaveText("q 0");
    proxy.finish(S_A, "A", 103);
    await expect(cardA.getByTestId("session-state")).toHaveText("idle");
    const reviews = page.getByTestId("review-list").locator("[data-testid^=review-item-]");
    await expect(reviews).toHaveCount(3);
    expect(await reviews.evaluateAll((els) => els.map((e) => e.getAttribute("data-testid")))).toEqual([
      "review-item-a-101",
      "review-item-a-102",
      "review-item-a-103",
    ]);
    expect(await reviews.evaluateAll((els) => els.map((e) => e.getAttribute("data-session-id")))).toEqual([
      S_A,
      S_A,
      S_A,
    ]);
    await expect(page.getByTestId("pr-cache-row-a").locator("..")).toContainText("(3 PRs)");

    // Repo B: a second session in the next lane.
    await page.getByTestId("pr-new-pr-b").click();
    await expect(page.getByTestId("pr-cache-row-b")).toHaveText(shortId(S_B));
    proxy.start(S_B, "B", 201);
    proxy.finish(S_B, "B", 201);
    await expect(page.getByTestId("review-item-b-201")).toBeVisible();
    const cards = page.getByTestId("agent-group-pr-reviewer").locator("[data-testid^=session-card-]");
    await expect(cards).toHaveCount(2);

    // Forget sessions: the cache empties, the old cards collapse; the next A makes a third session.
    await expect(page.getByTestId("pr-forget-sessions")).toBeEnabled();
    await page.getByTestId("pr-forget-sessions").click();
    await expect(page.getByTestId("pr-cache-row-a")).toHaveText("(none yet)");
    await expect(page.getByTestId("pr-cache-row-b")).toHaveText("(none yet)");
    await expect(page.getByTestId("earlier-sessions-toggle")).toHaveText("earlier sessions (2)");
    await page.getByTestId("pr-new-pr-a").click();
    await expect(page.getByTestId("pr-cache-row-a")).toHaveText(shortId(S_A2));
    await expect(cards).toHaveCount(1);
    await expect(page.getByTestId(`session-card-${S_A2}`)).toBeVisible();
    await page.getByTestId("earlier-sessions-toggle").click();
    await expect(cards).toHaveCount(3);
    await expect(cardA).toHaveCSS("opacity", "0.5");
    expect(mock.posts.map((p) => [p.path, JSON.stringify(p.body)])).toEqual([
      ["/demo/pr", '{"repo":"A"}'],
      ["/demo/pr", '{"repo":"A"}'],
      ["/demo/pr", '{"repo":"A"}'],
      ["/demo/pr", '{"repo":"B"}'],
      ["/demo/forget-sessions", '{"scenario":"pr"}'],
      ["/demo/pr", '{"repo":"A"}'],
    ]);

    // The inspector for the new session, with its held queue.
    mock.queues[S_A2] = { sessionId: S_A2, items: [] };
    await page.getByTestId(`session-card-${S_A2}`).click();
    const insp = page.getByTestId("session-inspector");
    await expect(insp.getByTestId("inspector-uuid")).toContainText(S_A2);
    await expect(insp.getByTestId("inspector-queue")).toContainText("Nothing held for this session.");
    await expect(insp.getByTestId("inspector-open-kagent")).toHaveAttribute("href", /\/agents\/5b1e02aa-[^/]+\/chat$/);
    await page.keyboard.press("Escape");
    await expect(insp).toBeHidden();

    // An activity row expands to its full text, the envelope line shown as the sender.
    const row = page.locator(`[data-testid=activity-row][data-message-id=m101]`);
    await expect(row).toHaveAttribute("data-kind", "send");
    await expect(row).toHaveAttribute("data-trace-id", TRACE(101));
    await row.getByRole("button").first().click();
    await expect(row.getByTestId("activity-detail-sender")).toContainText("from external caller · send · message m101");
    await expect(row.getByTestId("activity-detail-text")).toHaveText(prSend(S_A, "A", 101).preview);
    expect(errors).toEqual([]);
  });

  test("dark and light screenshots", async ({ browser }, testInfo) => {
    const context = await browser.newContext({ viewport: { width: 1440, height: 1100 }, deviceScaleFactor: 2 });
    const page = await context.newPage();
    const { errors } = await setup(page, busySnapshot());
    await page.goto("/ui/pr");
    await expect(page.getByTestId("connection-status")).toHaveText("Live");
    await expect(page.getByTestId(`session-card-${S_A}`)).toBeVisible();
    await page.getByTestId("earlier-sessions-toggle").click();
    const bg = () => page.evaluate(() => getComputedStyle(document.body).backgroundColor);
    expect(await bg()).toBe("rgb(8, 7, 12)");
    await page.screenshot({ path: testInfo.outputPath("pr-view-dark.png"), fullPage: true });
    await page.getByTestId("theme-toggle").click();
    expect(await bg()).toBe("rgb(246, 245, 249)");
    await page.screenshot({ path: testInfo.outputPath("pr-view-light.png"), fullPage: true });
    expect(errors).toEqual([]);
    await context.close();
  });
});

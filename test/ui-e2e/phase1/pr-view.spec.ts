// ui-e2e: P1/pr-view (plans/phase-1.md T10, ui-spec §9.2 flows 2, 3 and 4,
// test-strategy.md "Playwright"): the PR review view on the live cluster with
// real Haiku behind every click. Asserts on test IDs and attributes, never on
// review wording. PR numbers are the proxy's counters, so each test reads them
// from the proxy's answer to the click (the toast's data) instead of
// expecting #101. Each test starts with "Forget sessions", so the repo cache
// is empty and only its own sessions are current; forgotten cards from earlier
// runs stay collapsed under earlier-sessions. Every touched trace resolves in
// Grafana (ui-spec §9.2 item 10); the console-error guard is in lib/live.ts.
import path from "node:path";
import { expect, SHOT_DIR, test } from "../lib/live";
import {
  clickNewPr,
  expectReview,
  expectToast,
  expectTracesInGrafana,
  forgetPrSessions,
  grafanaBase,
  openPrView,
  prGroup,
  REVIEW_TIMEOUT,
  reviewItem,
  sessionCard,
  sessionCards,
  shortId,
  type DemoPr,
} from "../lib/pr";

test.describe("ui-e2e: P1/pr-view", () => {
  test("basic: first PR creates and caches a session, the second reuses it", async ({ page, request, browser }) => {
    const grafana = await grafanaBase(request);
    const traces = new Map<string, string>();
    await openPrView(page);
    await forgetPrSessions(page);
    await expect(sessionCards(page)).toHaveCount(0);

    // First PR on repo A: a new session, cached for A, one card that goes idle.
    const first = await clickNewPr(page, "A");
    expect(first.created, "the first click creates the session").toBe(true);
    await expectToast(page, first);
    await expect(page.getByTestId("pr-cache-row-a")).toHaveText(shortId(first.sessionId));
    await expect(page.getByTestId("pr-cache-row-a")).toHaveAttribute("data-session-id", first.sessionId);
    await expect(sessionCards(page)).toHaveCount(1);
    await expect(sessionCard(page, first.sessionId)).toHaveAttribute("data-state", "idle", { timeout: REVIEW_TIMEOUT });
    traces.set(first.traceId, await expectReview(page, first, grafana));

    // Second PR on repo A: the cached session, no new card.
    const second = await clickNewPr(page, "A");
    expect(second.created, "the second click reuses the session").toBe(false);
    expect(second.sessionId).toBe(first.sessionId);
    expect(second.pr, "PR numbers count up").toBeGreaterThan(first.pr);
    await expectToast(page, second);
    traces.set(second.traceId, await expectReview(page, second, grafana));
    await expect(sessionCards(page)).toHaveCount(1);
    await expect(sessionCard(page, first.sessionId)).toHaveAttribute("data-state", "idle", { timeout: REVIEW_TIMEOUT });
    await expect(page.getByTestId("pr-cache-row-a")).toHaveText(shortId(first.sessionId));

    await page.screenshot({ path: path.join(SHOT_DIR, "pr-basic.png"), fullPage: true });
    await expectTracesInGrafana(request, browser, grafana, traces);
  });

  test("queueing: three fast clicks queue behind one session and are reviewed in PR order", async ({
    page,
    request,
    browser,
  }) => {
    const grafana = await grafanaBase(request);
    const traces = new Map<string, string>();
    await openPrView(page);
    await forgetPrSessions(page);

    // Records the highest queue count any card shows, so a short-lived
    // "q n" can't slip between two polls.
    await page.evaluate(() => {
      const w = window as unknown as { __maxQueue: number };
      w.__maxQueue = 0;
      const read = () =>
        document.querySelectorAll<HTMLElement>('[data-testid="session-queue-count"]').forEach((el) => {
          w.__maxQueue = Math.max(w.__maxQueue, Number(el.dataset.count ?? "0"));
        });
      new MutationObserver(read).observe(document.body, {
        subtree: true,
        childList: true,
        attributes: true,
        attributeFilter: ["data-count"],
      });
    });

    // Each click returns once the proxy has queued the PR (the first after
    // CreateSession), so these are as fast as a person can click.
    const clicks: DemoPr[] = [];
    for (let i = 0; i < 3; i++) clicks.push(await clickNewPr(page, "A"));
    const sessionId = clicks[0].sessionId;
    for (const c of clicks) expect(c.sessionId, `PR #${c.pr} goes to the one session`).toBe(sessionId);
    expect(clicks.map((c) => c.pr), "PR numbers in click order").toEqual([...clicks.map((c) => c.pr)].sort((a, b) => a - b));
    await expect(sessionCards(page)).toHaveCount(1);
    const count = sessionCard(page, sessionId).getByTestId("session-queue-count");

    // The queue count rises above 0, then drains back to 0.
    await expect
      .poll(() => page.evaluate(() => (window as unknown as { __maxQueue: number }).__maxQueue), {
        message: "session-queue-count rises above 0",
        timeout: 30_000,
      })
      .toBeGreaterThan(0);
    for (const c of clicks) traces.set(c.traceId, await expectReview(page, c, grafana));
    await expect(count).toHaveAttribute("data-count", "0", { timeout: REVIEW_TIMEOUT });
    await expect(count).toHaveText("q 0");
    await expect(sessionCard(page, sessionId)).toHaveAttribute("data-state", "idle", { timeout: REVIEW_TIMEOUT });

    // The three reviews are in the list in PR order, all from the one session.
    const ours = new Set(clicks.map((c) => `review-item-a-${c.pr}`));
    const order = (await page.locator('[data-testid^="review-item-a-"]').evaluateAll((els) =>
      els.map((e) => e.getAttribute("data-testid")),
    )).filter((id) => id && ours.has(id));
    expect(order, "reviews in PR order").toEqual(clicks.map((c) => `review-item-a-${c.pr}`));
    for (const c of clicks) await expect(reviewItem(page, "A", c.pr)).toHaveAttribute("data-session-id", sessionId);
    await expect(sessionCards(page)).toHaveCount(1);

    await page.screenshot({ path: path.join(SHOT_DIR, "pr-queueing.png"), fullPage: true });
    await expectTracesInGrafana(request, browser, grafana, traces);
  });

  test("two repos and forget: A and B get two sessions, forget then A gets a third", async ({
    page,
    request,
    browser,
  }) => {
    const grafana = await grafanaBase(request);
    const traces = new Map<string, string>();
    await openPrView(page);
    await forgetPrSessions(page);

    const a = await clickNewPr(page, "A");
    const b = await clickNewPr(page, "B");
    expect(a.created && b.created, "each repo's first PR creates its session").toBe(true);
    expect(b.sessionId, "repo B has its own session").not.toBe(a.sessionId);
    await expect(page.getByTestId("pr-cache-row-a")).toHaveAttribute("data-session-id", a.sessionId);
    await expect(page.getByTestId("pr-cache-row-b")).toHaveAttribute("data-session-id", b.sessionId);
    await expect(page.getByTestId("pr-cache-row-b")).toHaveText(shortId(b.sessionId));
    await expect(sessionCards(page)).toHaveCount(2);
    traces.set(a.traceId, await expectReview(page, a, grafana));
    traces.set(b.traceId, await expectReview(page, b, grafana));

    // Forget: both cards leave the current lanes; the next A creates a third session.
    await forgetPrSessions(page);
    await expect(sessionCards(page)).toHaveCount(0);
    const c = await clickNewPr(page, "A");
    expect(c.created, "after forget, A's next PR creates a session").toBe(true);
    expect([a.sessionId, b.sessionId], "a third session").not.toContain(c.sessionId);
    await expect(page.getByTestId("pr-cache-row-a")).toHaveAttribute("data-session-id", c.sessionId);
    await expect(page.getByTestId("pr-cache-row-b")).toHaveText("(none yet)");
    await expect(sessionCards(page)).toHaveCount(1);
    await expect(sessionCard(page, c.sessionId)).toBeVisible();
    traces.set(c.traceId, await expectReview(page, c, grafana));

    // The two forgotten sessions are under "earlier sessions", shown once expanded.
    const toggle = prGroup(page).getByTestId("earlier-sessions-toggle");
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await expect(sessionCard(page, a.sessionId)).toHaveCount(0);
    await toggle.click();
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
    const earlier = prGroup(page).getByTestId("earlier-sessions");
    await expect(earlier.getByTestId(`session-card-${a.sessionId}`)).toBeVisible();
    await expect(earlier.getByTestId(`session-card-${b.sessionId}`)).toBeVisible();
    await expect(earlier.getByTestId(`session-card-${c.sessionId}`)).toHaveCount(0);

    await page.screenshot({ path: path.join(SHOT_DIR, "pr-two-repos.png"), fullPage: true });
    await expectTracesInGrafana(request, browser, grafana, traces);
  });
});

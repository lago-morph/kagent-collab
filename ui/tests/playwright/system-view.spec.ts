// ui-component (Playwright, Chrome, mocked backend through vite preview):
// System view loads, empty states, offline banner, reconnect with
// Last-Event-ID, resync on a new epoch, dark and light screenshots.
import { expect, test, type Page } from "@playwright/test";
import emptySnapshot from "../../../test/fixtures/ui-types/snapshot-empty.json" with { type: "json" };
import type { Snapshot } from "../../src/api/types";
import { EPOCH, GRAFANA, healthOk, phase0Snapshot, traceA, traceB } from "../fixtures";
import { MockProxy, watchConsole } from "./mockProxy";

const NEW_EPOCH = "feedfacecafebeef";
const traceC = { ...traceA, traceId: "c".repeat(32), root: "POST /agents/kagent/echo-a", start: "2026-11-30T17:05:00.000Z" };
const traceD = { ...traceA, traceId: "d".repeat(32), root: "POST /agents/kagent/echo-b", start: "2026-11-30T17:05:30.000Z" };

async function setup(page: Page, configure: (m: MockProxy) => void) {
  const errors = watchConsole(page);
  const mock = new MockProxy(page);
  mock.health = healthOk();
  configure(mock);
  await mock.install();
  return { mock, errors };
}

test.describe("ui-component: system view", () => {
  test("loads: backends, Agents, empty collab objects, recent traces, footer, Live", async ({ page }) => {
    const { errors } = await setup(page, (m) => {
      m.snapshots = [phase0Snapshot()];
    });
    await page.goto("/ui/");
    await expect(page).toHaveURL(/\/ui\/system$/);
    await expect(page.getByTestId("tab-system")).toBeVisible();
    await expect(page.getByTestId("connection-status")).toHaveText("Live");
    await expect(page.getByTestId("agent-row-echo-a")).toContainText("2 sessions");
    await expect(page.getByTestId("agent-row-echo-b")).toContainText("0 sessions");
    await expect(page.getByTestId("agent-row-echo-a").getByTestId("agent-link")).toHaveAttribute(
      "href",
      "http://127.0.0.1:4173/agents/kagent/echo-a",
    );
    await expect(page.getByTestId("empty-collab-objects")).toBeVisible();
    await expect(page.getByTestId(`trace-row-${traceB.traceId}`)).toContainText("POST /agents/kagent/echo-b");
    const href = await page.getByTestId(`trace-row-${traceA.traceId}`).getByTestId("trace-link").getAttribute("href");
    expect(href?.startsWith(`${GRAFANA}/explore?left=`)).toBe(true);
    for (const item of ["proxy", "controller", "agentgateway", "telemetry"]) {
      await expect(page.getByTestId(`footer-health-${item}`)).toHaveText(`${item} ok`);
    }
    await expect(page.getByTestId("footer-build")).toHaveText("phase 0 · build 1a2b3c4d");
    await expect(page.getByTestId("grafana-link")).toHaveAttribute("href", `${GRAFANA}/`);
    expect(errors).toEqual([]);
  });

  test("empty states", async ({ page }) => {
    const { errors } = await setup(page, (m) => {
      m.snapshots = [emptySnapshot as Snapshot];
    });
    await page.goto("/ui/system");
    await expect(page.getByTestId("empty-agents")).toBeVisible();
    await expect(page.getByTestId("empty-collab-objects")).toBeVisible();
    await expect(page.getByTestId("empty-recent-traces")).toHaveText(/No traces yet/);
    expect(errors).toEqual([]);
  });

  test("offline banner when the proxy is unreachable from the start", async ({ page }) => {
    await setup(page, (m) => {
      m.snapshots = [phase0Snapshot()];
      m.down = true;
    });
    await page.goto("/ui/system");
    await expect(page.getByTestId("state-offline")).toBeVisible();
    await expect(page.getByTestId("connection-status")).toHaveText("Offline");
  });

  test("offline banner keeps the last state and says when it was live", async ({ page }) => {
    const { mock } = await setup(page, (m) => {
      m.snapshots = [phase0Snapshot()];
    });
    await page.goto("/ui/system");
    await expect(page.getByTestId("connection-status")).toHaveText("Live");
    mock.down = true;
    // The stream drops; after 5 s without it the store checks health, which fails.
    await expect(page.getByTestId("state-offline")).toContainText(/Offline, showing state as of \d\d:\d\d:\d\d/, {
      timeout: 15_000,
    });
    await expect(page.getByTestId("agent-row-echo-a")).toBeVisible();
    // The proxy comes back: the stream reconnects and the page is live again.
    mock.down = false;
    await expect(page.getByTestId("connection-status")).toHaveText("Live", { timeout: 15_000 });
    await expect(page.getByTestId("state-offline")).toHaveCount(0);
  });

  test("reconnects with Last-Event-ID and catches up", async ({ page }) => {
    const { mock, errors } = await setup(page, (m) => {
      m.snapshots = [phase0Snapshot({ seq: 3 })];
      m.script = [
        [{ id: `${EPOCH}.4`, event: "trace", data: traceC }],
        [{ id: `${EPOCH}.5`, event: "trace", data: traceD }],
      ];
    });
    await page.goto("/ui/system");
    await expect(page.getByTestId(`trace-row-${traceC.traceId}`)).toBeVisible();
    await expect(page.getByTestId(`trace-row-${traceD.traceId}`)).toBeVisible();
    expect(mock.eventsRequests[0]).toMatchObject({ since: "3", lastEventId: null });
    expect(mock.eventsRequests[1]).toMatchObject({ since: "3", lastEventId: `${EPOCH}.4` });
    expect(mock.snapshotCount).toBe(1);
    expect(errors).toEqual([]);
  });

  test("resync on a new epoch: drops the old state, reloads the snapshot, reopens from its seq", async ({ page }) => {
    const { mock, errors } = await setup(page, (m) => {
      m.snapshots = [
        phase0Snapshot({ seq: 3, recentTraces: [traceA] }),
        phase0Snapshot({ epoch: NEW_EPOCH, seq: 7, recentTraces: [traceB], sessions: [] }),
      ];
      m.script = [[{ event: "resync", data: { reason: "epoch" } }]];
    });
    await page.goto("/ui/system");
    await expect(page.getByTestId(`trace-row-${traceB.traceId}`)).toBeVisible();
    await expect(page.getByTestId(`trace-row-${traceA.traceId}`)).toHaveCount(0);
    await expect(page.getByTestId("agent-row-echo-a")).toContainText("0 sessions");
    expect(mock.snapshotCount).toBe(2);
    await expect.poll(() => mock.eventsRequests.length).toBeGreaterThanOrEqual(2);
    // A new EventSource: the fresh snapshot's seq, and no stale Last-Event-ID.
    expect(mock.eventsRequests[1]).toMatchObject({ since: "7", lastEventId: null });
    expect(errors).toEqual([]);
  });

  test("dark and light screenshots", async ({ browser }, testInfo) => {
    const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2 });
    const page = await context.newPage();
    const { errors } = await setup(page, (m) => {
      m.snapshots = [phase0Snapshot()];
    });
    await page.goto("/ui/system");
    await expect(page.getByTestId("connection-status")).toHaveText("Live");
    await expect(page.getByTestId("footer-health-telemetry")).toHaveText("telemetry ok");
    const bg = () => page.evaluate(() => getComputedStyle(document.body).backgroundColor);

    expect(await bg()).toBe("rgb(8, 7, 12)"); // theme.ts dark bg #08070c
    await page.screenshot({ path: testInfo.outputPath("system-view-dark.png"), fullPage: true });

    await page.getByTestId("theme-toggle").click();
    await expect(page.getByTestId("theme-toggle")).toHaveAttribute("data-mode", "light");
    expect(await bg()).toBe("rgb(246, 245, 249)"); // theme.ts light bg #f6f5f9
    await page.screenshot({ path: testInfo.outputPath("system-view-light.png"), fullPage: true });

    // The choice survives a reload.
    await page.reload();
    await expect(page.getByTestId("theme-toggle")).toHaveAttribute("data-mode", "light");
    expect(errors).toEqual([]);
    await context.close();
  });
});

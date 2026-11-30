// ui-e2e (test-strategy.md "Playwright"): Playwright on Chrome against the live
// cluster kagent-collab-p<n>, through the demo port-forwards (proxy :8090,
// kagent UI through kagent-front :8082, Grafana :3000). Serial, one retry,
// traces and video kept on failure, as in Go e2e.
//
// Run with `make ui-e2e PHASE=n`. It runs in the pinned Playwright image
// (hack/tool.sh, host networking) from ui/, so @playwright/test resolves from
// ui/node_modules through NODE_PATH; UI_E2E_PHASE picks the phase directory.
import { defineConfig, devices } from "@playwright/test";
import path from "node:path";

const phase = process.env.UI_E2E_PHASE ?? "0";
const here = __dirname;

export default defineConfig({
  testDir: path.join(here, `phase${phase}`),
  outputDir: path.join(here, "out", "results"),
  fullyParallel: false,
  workers: 1,
  retries: 1,
  forbidOnly: true,
  timeout: 180_000,
  expect: { timeout: 30_000 },
  reporter: [["list"]],
  use: {
    trace: "retain-on-failure",
    video: "retain-on-failure",
    screenshot: "only-on-failure",
  },
  projects: [
    {
      name: "chrome",
      // deviceScaleFactor 2: the screenshots are for people (ai/demos/).
      use: { ...devices["Desktop Chrome"], viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2 },
    },
  ],
});

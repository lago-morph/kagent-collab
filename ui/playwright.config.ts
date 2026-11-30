// ui-component (Playwright): the built UI served by `vite preview`, with the
// proxy mocked through page.route (architecture/ui.md "Tests"). Chrome only
// (test-strategy.md "Playwright"). Run with `make ui-test`, which builds
// first; the cluster-backed ui-e2e tests live in test/ui-e2e/ (T15).
import { defineConfig, devices } from "@playwright/test";

const PORT = 4173;

export default defineConfig({
  testDir: "tests/playwright",
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  retries: 0,
  reporter: [["list"]],
  outputDir: "test-results",
  use: {
    baseURL: `http://127.0.0.1:${PORT}`,
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
  },
  projects: [{ name: "chrome", use: { ...devices["Desktop Chrome"] } }],
  webServer: {
    command: `node node_modules/vite/bin/vite.js preview --port ${PORT} --strictPort --host 127.0.0.1`,
    url: `http://127.0.0.1:${PORT}/ui/`,
    reuseExistingServer: false,
    timeout: 60_000,
  },
});

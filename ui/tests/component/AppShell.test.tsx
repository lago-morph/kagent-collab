// ui-component: AppShell with fixtures (Vitest + RTL + MSW).
import { act, fireEvent, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import snapshotPhase4 from "../../../test/fixtures/ui-types/snapshot.json" with { type: "json" };
import type { Snapshot } from "../../src/api/types";
import { THEME_STORAGE_KEY } from "../../src/theme/mode";
import { FakeEventSource } from "../fakeEventSource";
import { GRAFANA, healthOk, healthTelemetryDown, phase0Snapshot } from "../fixtures";
import { healthHandler, renderApp, server, settle, snapshotHandler, unavailable, useMockProxy } from "./harness";

let cleanup: (() => void) | undefined;
afterEach(() => cleanup?.());

describe("ui-component: AppShell", () => {
  useMockProxy();

  it("has only the System tab and no policy badges in phase 0, the footer health, phase and build", async () => {
    server.use(snapshotHandler(phase0Snapshot()), healthHandler(healthOk()));
    cleanup = renderApp().unmountAll;
    await settle();
    expect(await screen.findByTestId("tab-system")).toHaveTextContent("System");
    expect(screen.queryByTestId("tab-pr")).toBeNull();
    expect(screen.queryByTestId("tab-incident")).toBeNull();
    await waitFor(() => expect(screen.getByTestId("footer-build")).toHaveTextContent("phase 0 · build 1a2b3c4d"));
    expect(screen.queryByTestId(/^policy-badge-/)).toBeNull();
    for (const item of ["proxy", "controller", "agentgateway", "telemetry"]) {
      await waitFor(() => expect(screen.getByTestId(`footer-health-${item}`)).toHaveTextContent(`${item} ok`));
      expect(screen.getByTestId(`footer-health-${item}`).getAttribute("href")).toContain(`${GRAFANA}/explore?left=`);
    }
    expect(screen.getByTestId("grafana-link")).toHaveAttribute("href", `${GRAFANA}/`);
    expect(screen.queryByTestId("state-telemetry-delayed")).toBeNull();
  });

  it("shows Live once the stream opens", async () => {
    server.use(snapshotHandler(phase0Snapshot()), healthHandler(healthOk()));
    cleanup = renderApp().unmountAll;
    await settle();
    await screen.findByTestId("agent-row-echo-a");
    expect(screen.getByTestId("connection-status")).toHaveTextContent("Connecting…");
    act(() => FakeEventSource.last().open());
    expect(screen.getByTestId("connection-status")).toHaveTextContent("Live");
  });

  it("shows the policy badges a later phase has (phase 4 sample)", async () => {
    server.use(snapshotHandler(snapshotPhase4 as Snapshot), healthHandler(healthOk()));
    cleanup = renderApp().unmountAll;
    await settle();
    expect(await screen.findByTestId("policy-badge-a2a")).toHaveTextContent("A2A: enforced");
    expect(screen.getByTestId("policy-badge-kv")).toHaveTextContent("KV: enforced");
    expect(screen.getByTestId("policy-badge-channel")).toHaveTextContent("Channel: enforced");
    expect(screen.queryByTestId("policy-badge-object")).toBeNull(); // from phase 5 (objects)
  });

  it("warns that telemetry is delayed when the collector or otel-lgtm is down", async () => {
    server.use(snapshotHandler(phase0Snapshot()), healthHandler(healthTelemetryDown()));
    cleanup = renderApp().unmountAll;
    await settle();
    expect(await screen.findByTestId("state-telemetry-delayed")).toHaveTextContent("Telemetry delayed");
    expect(screen.getByTestId("footer-health-telemetry")).toHaveTextContent("telemetry down");
    expect(screen.getByTestId("footer-health-controller")).toHaveTextContent("controller ok");
  });

  it("shows the offline banner when the proxy is unreachable", async () => {
    server.use(unavailable("snapshot"), unavailable("health"));
    cleanup = renderApp().unmountAll;
    await settle();
    expect(await screen.findByTestId("state-offline")).toHaveTextContent("Offline");
    expect(screen.getByTestId("connection-status")).toHaveTextContent("Offline");
  });

  it("toggles the theme, dark by default, and keeps the choice in local storage", async () => {
    server.use(snapshotHandler(phase0Snapshot()), healthHandler(healthOk()));
    cleanup = renderApp().unmountAll;
    await settle();
    const toggle = await screen.findByTestId("theme-toggle");
    expect(toggle).toHaveAttribute("data-mode", "dark");
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("data-mode", "light");
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBe("light");
  });
});

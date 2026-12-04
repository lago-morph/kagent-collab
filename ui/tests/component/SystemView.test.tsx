// ui-component: SystemView with fixtures (Vitest + RTL + MSW).
import { act, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import snapshotPhase4 from "../../../test/fixtures/ui-types/snapshot.json" with { type: "json" };
import emptySnapshot from "../../../test/fixtures/ui-types/snapshot-empty.json" with { type: "json" };
import type { Snapshot } from "../../src/api/types";
import { FakeEventSource } from "../fakeEventSource";
import { EPOCH, healthOk, healthTelemetryDown, phase0Snapshot, traceA, traceB } from "../fixtures";
import { healthHandler, KAGENT_BASE, renderApp, server, settle, snapshotHandler, useMockProxy } from "./harness";

let cleanup: (() => void) | undefined;
afterEach(() => cleanup?.());

describe("ui-component: SystemView", () => {
  useMockProxy();

  it("shows backends, Agents with kagent links, empty collab objects and recent traces", async () => {
    server.use(snapshotHandler(phase0Snapshot()), healthHandler(healthOk()));
    cleanup = renderApp().unmountAll;
    await settle();

    const echoA = await screen.findByTestId("agent-row-echo-a");
    expect(echoA).toHaveTextContent("kagent/echo-a");
    expect(echoA).toHaveTextContent("2 sessions");
    expect(within(echoA).getByTestId("agent-link")).toHaveAttribute("href", `${KAGENT_BASE}/agents/kagent/echo-a`);
    expect(within(echoA).getByTestId("agent-link")).toHaveAttribute("target", "_blank");
    expect(screen.getByTestId("agent-row-echo-b")).toHaveTextContent("0 sessions");

    expect(screen.getByTestId("empty-collab-objects")).toHaveTextContent("No collab objects in the cluster yet");

    // Newest first.
    const rows = within(screen.getByTestId("system-recent-traces")).getAllByTestId(/^trace-row-/);
    expect(rows.map((r) => r.getAttribute("data-trace-id"))).toEqual([traceB.traceId, traceA.traceId]);
    expect(rows[0]).toHaveTextContent("POST /agents/kagent/echo-b");
    expect(rows[0]).toHaveTextContent("error");

    await waitFor(() => expect(screen.getByTestId("backend-controller")).toHaveTextContent("ok"));
    expect(screen.getByTestId("backend-controller")).toHaveTextContent("kagent v1.0.1");
    expect(screen.getByTestId("backend-proxy")).toHaveTextContent("build 1a2b3c4d");
    const link = within(rows[1]).getByTestId("trace-link");
    expect(decodeURIComponent(link.getAttribute("href")!)).toContain(
      `http://localhost:3000/grafana/explore?left={"datasource":"tempo","queries":[{"queryType":"traceql","query":"${traceA.traceId}"}]}`,
    );
  });

  it("shows the empty states of an empty phase 0 snapshot", async () => {
    server.use(snapshotHandler(emptySnapshot as Snapshot), healthHandler(healthOk()));
    cleanup = renderApp().unmountAll;
    await settle();
    expect(await screen.findByTestId("empty-agents")).toBeInTheDocument();
    expect(screen.getByTestId("empty-recent-traces")).toHaveTextContent("No traces yet");
    expect(screen.getByTestId("empty-collab-objects")).toBeInTheDocument();
  });

  it("shows skeletons on first load", () => {
    server.use(
      snapshotHandler(phase0Snapshot()),
      healthHandler(healthOk()),
    );
    const { container, unmountAll } = renderApp();
    cleanup = unmountAll;
    expect(container.querySelectorAll(".ant-skeleton").length).toBeGreaterThanOrEqual(4);
  });

  it("names an unhealthy backend with its detail", async () => {
    server.use(snapshotHandler(phase0Snapshot()), healthHandler(healthTelemetryDown()));
    cleanup = renderApp().unmountAll;
    await settle();
    const row = await screen.findByTestId("backend-telemetry");
    await waitFor(() => expect(row).toHaveAttribute("data-ok", "false"));
    expect(row).toHaveTextContent("down");
    expect(row).toHaveTextContent("503 Service Unavailable");
  });

  it("lists collab objects with their policy mode when they exist (phase 4 sample)", async () => {
    server.use(snapshotHandler(snapshotPhase4 as Snapshot), healthHandler(healthOk()));
    cleanup = renderApp().unmountAll;
    await settle();
    expect(await screen.findByTestId("collab-object-kvstore-pr-tips")).toHaveTextContent("enforced");
    expect(screen.getByTestId("collab-object-channel-platform-incidents")).toHaveTextContent("enforced");
    expect(screen.getByTestId("collab-object-objectstore-pr-context")).toHaveTextContent("open");
  });

  it("adds a recent trace from the event stream", async () => {
    server.use(snapshotHandler(phase0Snapshot({ seq: 3, recentTraces: [] })), healthHandler(healthOk()));
    cleanup = renderApp().unmountAll;
    await settle();
    await screen.findByTestId("empty-recent-traces");
    act(() => {
      FakeEventSource.last().open();
      FakeEventSource.last().emit("trace", `${EPOCH}.4`, traceA);
    });
    expect(await screen.findByTestId(`trace-row-${traceA.traceId}`)).toBeInTheDocument();
  });
});

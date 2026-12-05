// ui-component: DemoControls (Vitest + RTL + MSW): the buttons post the
// right bodies, show a spinner until the proxy accepts, then a toast with
// the trace ID and "queued n"; each error code gets its own error toast;
// Forget sessions is disabled while a PR queue is non-empty, with a tooltip.
import { act, fireEvent, screen, waitFor } from "@testing-library/react";
import { delay, http, HttpResponse } from "msw";
import { afterEach, describe, expect, it } from "vitest";
import { FORGET_DISABLED_TIP } from "../../src/components/DemoControls/text";
import { FakeEventSource } from "../fakeEventSource";
import { healthOk } from "../fixtures";
import { busySnapshot, caches, phase1Snapshot, prResponse, S_A, TRACE } from "../prFixtures";
import { healthHandler, renderApp, server, settle, snapshotHandler, useMockProxy } from "./harness";

let cleanup: (() => void) | undefined;
afterEach(() => cleanup?.());

async function open(snapshot = phase1Snapshot()) {
  server.use(snapshotHandler(snapshot), healthHandler(healthOk()));
  cleanup = renderApp("/pr").unmountAll;
  await settle();
  act(() => FakeEventSource.last().open());
}

describe("ui-component: DemoControls", () => {
  useMockProxy();

  it("posts {repo} for A and B and toasts the PR, the session, 'queued n' and the trace ID", async () => {
    const bodies: unknown[] = [];
    server.use(
      http.post("*/ui/api/demo/pr", async ({ request }) => {
        const body = (await request.json()) as { repo: "A" | "B" };
        bodies.push(body);
        return HttpResponse.json(
          body.repo === "A"
            ? prResponse({ pr: 101, created: true, traceId: TRACE(101) })
            : prResponse({ repo: "B", pr: 201, queued: true, queuePosition: 2, traceId: TRACE(201) }),
          { status: 202 },
        );
      }),
    );
    await open();
    fireEvent.click(await screen.findByTestId("pr-new-pr-a"));
    expect(await screen.findByText(/Sent PR #101 to new session 2e3f4a5b/)).toBeInTheDocument();
    fireEvent.click(screen.getByTestId("pr-new-pr-b"));
    expect(await screen.findByText(/Sent PR #201 to 2e3f4a5b, queued 2/)).toBeInTheDocument();
    expect(bodies).toEqual([{ repo: "A" }, { repo: "B" }]);
    const toasts = screen.getAllByTestId("demo-toast");
    expect(toasts.map((t) => t.getAttribute("data-trace-id"))).toEqual([TRACE(101), TRACE(201)]);
    expect(toasts[1]).toHaveTextContent(`trace ${TRACE(201)}`);
  });

  it("shows a spinner and disables the button until the proxy accepts", async () => {
    server.use(
      http.post("*/ui/api/demo/pr", async () => {
        await delay(150);
        return HttpResponse.json(prResponse(), { status: 202 });
      }),
    );
    await open();
    const a = await screen.findByTestId("pr-new-pr-a");
    fireEvent.click(a);
    await waitFor(() => expect(a).toBeDisabled());
    expect(a.className).toMatch(/ant-btn-loading/);
    expect(screen.getByTestId("pr-new-pr-b")).toBeEnabled();
    await waitFor(() => expect(a).toBeEnabled(), { timeout: 2000 });
    expect(await screen.findByText(/Sent PR #102 to 2e3f4a5b/)).toBeInTheDocument();
  });

  it("posts {scenario: 'pr'} for Forget sessions", async () => {
    let body: unknown;
    server.use(
      http.post("*/ui/api/demo/forget-sessions", async ({ request }) => {
        body = await request.json();
        return HttpResponse.json({ caches: caches(null, null) });
      }),
    );
    await open();
    fireEvent.click(await screen.findByTestId("pr-forget-sessions"));
    expect(await screen.findByText(/Forgot the PR sessions/)).toBeInTheDocument();
    expect(body).toEqual({ scenario: "pr" });
  });

  it.each([
    ["invalid_argument", 400, 'repo must be "A" or "B"', /Request rejected \(invalid_argument\): repo must be/],
    ["not_found", 404, "Agent kagent/pr-reviewer not found", /pr-reviewer not found \(not_found\)/],
    ["failed_precondition", 412, "not now", /Not possible right now \(failed_precondition\): not now/],
    ["unavailable", 503, "CreateSession took longer than 20s", /controller unreachable \(unavailable\): CreateSession/],
    ["internal", 500, "boom", /Proxy error \(internal\): boom/],
  ])("shows the %s error code", async (code, status, message, shown) => {
    server.use(http.post("*/ui/api/demo/pr", () => HttpResponse.json({ error: { code, message } }, { status })));
    await open();
    fireEvent.click(await screen.findByTestId("pr-new-pr-a"));
    expect(await screen.findByTestId("demo-error")).toHaveTextContent(shown);
    expect(screen.getByTestId("pr-new-pr-a")).toBeEnabled();
  });

  it("says the proxy is unreachable when the request gets no answer", async () => {
    server.use(http.post("*/ui/api/demo/pr", () => HttpResponse.error()));
    await open();
    fireEvent.click(await screen.findByTestId("pr-new-pr-a"));
    expect(await screen.findByTestId("demo-error")).toHaveTextContent("Proxy unreachable");
  });

  it("disables Forget sessions while a PR session has a queue, with the reason in a tooltip", async () => {
    await open(busySnapshot());
    const forget = await screen.findByTestId("pr-forget-sessions");
    expect(forget).toBeDisabled();
    const wrap = forget.closest("[data-testid=control-tooltip]")!;
    expect(wrap).toHaveAttribute("data-tip", FORGET_DISABLED_TIP);
    fireEvent.mouseEnter(wrap);
    expect(await screen.findByText(FORGET_DISABLED_TIP)).toBeInTheDocument();
    expect(screen.getByTestId("pr-new-pr-a")).toBeEnabled(); // a busy target queues; not an error
    expect(busySnapshot().sessions.find((s) => s.id === S_A)?.queueDepth).toBe(1);
  });

  it("disables the PR buttons while the controller is unreachable", async () => {
    const h = healthOk();
    h.checks.controller = { ok: false, detail: "dial tcp: refused", checkedAt: h.checks.controller.checkedAt };
    server.use(snapshotHandler(phase1Snapshot()), healthHandler(h));
    cleanup = renderApp("/pr").unmountAll;
    await settle();
    await waitFor(() => expect(screen.getByTestId("pr-new-pr-a")).toBeDisabled());
    expect(screen.getByTestId("pr-new-pr-a").closest("[data-testid=control-tooltip]")).toHaveAttribute(
      "data-tip",
      "controller unreachable",
    );
  });
});

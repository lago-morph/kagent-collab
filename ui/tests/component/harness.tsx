// Renders the app against a mocked proxy: MSW for /ui/api/snapshot and
// /ui/api/health (as kagent's UI tests do), and a scriptable EventSource.
import { act, render } from "@testing-library/react";
import { http, HttpResponse, type HttpHandler } from "msw";
import { setupServer } from "msw/node";
import { MemoryRouter } from "react-router-dom";
import { afterAll, afterEach, beforeAll, beforeEach } from "vitest";
import { App } from "../../src/App";
import { openEvents, type EventSourceCtor } from "../../src/api/client";
import type { Health, Snapshot } from "../../src/api/types";
import { LiveStore } from "../../src/store/live";
import { StoreProvider } from "../../src/store/store";
import { ThemeModeProvider } from "../../src/theme/mode";
import type { ReactElement, ReactNode } from "react";
import { FakeEventSource } from "../fakeEventSource";

export const KAGENT_BASE = "http://localhost:8082";

export const server = setupServer();

export function useMockProxy(): void {
  beforeAll(() => server.listen({ onUnhandledRequest: "error" }));
  beforeEach(() => {
    FakeEventSource.reset();
    window.localStorage.clear();
  });
  afterEach(() => server.resetHandlers());
  afterAll(() => server.close());
}

export const snapshotHandler = (snap: Snapshot): HttpHandler =>
  http.get("*/ui/api/snapshot", () => HttpResponse.json(snap));
export const healthHandler = (h: Health): HttpHandler => http.get("*/ui/api/health", () => HttpResponse.json(h));
export const unavailable = (path: "snapshot" | "health"): HttpHandler =>
  http.get(`*/ui/api/${path}`, () =>
    HttpResponse.json({ error: { code: "unavailable", message: "proxy down" } }, { status: 503 }),
  );

/** Starts a live store on the mocked proxy and renders the app at /system. */
export function renderApp(path = "/system") {
  const store = new LiveStore({
    openEvents: (since, h) => openEvents(since, h, FakeEventSource as unknown as EventSourceCtor),
  });
  store.start();
  const utils = render(
    <MemoryRouter initialEntries={[path]}>
      <App store={store} kagentBase={KAGENT_BASE} />
    </MemoryRouter>,
  );
  return { ...utils, store, unmountAll: () => (store.stop(), utils.unmount()) };
}

/**
 * Renders one component inside the theme and a store already holding a
 * snapshot and health, without the stream (for components on their own).
 */
export function renderWithStore(ui: ReactElement, opts: { snapshot?: Snapshot; health?: Health } = {}) {
  const store = new LiveStore();
  if (opts.snapshot) store.dispatch({ type: "snapshot", snapshot: opts.snapshot });
  if (opts.health) store.dispatch({ type: "health", health: opts.health });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <MemoryRouter>
      <ThemeModeProvider>
        <StoreProvider store={store}>{children}</StoreProvider>
      </ThemeModeProvider>
    </MemoryRouter>
  );
  const utils = render(ui, { wrapper });
  return { ...utils, store };
}

/** Lets the mocked fetches resolve inside act, so React applies them before asserting. */
export async function settle(ms = 30): Promise<void> {
  await act(async () => {
    await new Promise((r) => setTimeout(r, ms));
  });
}

// A mocked proxy for the Playwright component tests. page.route answers
// /ui/api/snapshot and /ui/api/health. /ui/api/events is continued to a small
// real HTTP server in the test process, because Chromium adds Last-Event-ID
// below the request interception layer (page.route never sees it); the server
// sees the real request. It plays a script, one SSE response per request, and
// records each request's URL and Last-Event-ID.
import { createServer, type IncomingMessage, type Server, type ServerResponse } from "node:http";
import type { AddressInfo } from "node:net";
import type { Page, Route } from "@playwright/test";
import type { EventType, Health, Snapshot } from "../../src/api/types";

export interface SseEvent {
  /** `<epoch>.<seq>`; omitted for resync, which has no id. */
  id?: string;
  event: EventType;
  data: unknown;
}

export interface EventsRequest {
  url: string;
  since: string | null;
  lastEventId: string | null;
}

/** One SSE response body; the server ends it afterwards, as a real drop would. */
export function sseBody(events: SseEvent[], retryMs = 300): string {
  let body = `retry: ${retryMs}\n\n`;
  for (const e of events) {
    if (e.id !== undefined) body += `id: ${e.id}\n`;
    body += `event: ${e.event}\ndata: ${JSON.stringify(e.data)}\n\n`;
  }
  return body;
}

export class MockProxy {
  snapshots: Snapshot[] = [];
  health: Health | null = null;
  /** SSE responses in order; after the script, an idle stream (heartbeat only). */
  script: SseEvent[][] = [];
  /** When true, every /ui/api request fails as if the proxy were gone. */
  down = false;
  readonly eventsRequests: EventsRequest[] = [];
  snapshotCount = 0;
  private sse: Server | null = null;

  constructor(private page: Page) {}

  async install(): Promise<void> {
    this.sse = createServer((req, res) => this.serveEvents(req, res));
    await new Promise<void>((resolve) => this.sse!.listen(0, "127.0.0.1", resolve));
    this.page.once("close", () => this.sse?.close());
    await this.page.route(/\/ui\/api\//, (route) => this.handle(route));
  }

  private serveEvents(req: IncomingMessage, res: ServerResponse): void {
    const url = new URL(req.url ?? "/", "http://mock");
    const lastEventId = req.headers["last-event-id"];
    this.eventsRequests.push({
      url: `/ui/api/events${url.search}`,
      since: url.searchParams.get("since"),
      lastEventId: typeof lastEventId === "string" ? lastEventId : null,
    });
    const next = this.script.shift();
    res.writeHead(200, {
      "content-type": "text/event-stream",
      "cache-control": "no-cache",
      "access-control-allow-origin": "*",
    });
    // Idle: a heartbeat, then a reconnect well within the 5 s grace.
    res.end(next ? sseBody(next) : "retry: 1000\n\n: hb\n\n");
  }

  private async handle(route: Route): Promise<void> {
    const req = route.request();
    const url = new URL(req.url());
    if (this.down) {
      await route.abort("connectionrefused");
      return;
    }
    switch (url.pathname) {
      case "/ui/api/snapshot": {
        const snap = this.snapshots.length > 1 ? this.snapshots.shift()! : this.snapshots[0];
        this.snapshotCount++;
        await route.fulfill({ json: snap });
        return;
      }
      case "/ui/api/health":
        await route.fulfill({ json: this.health });
        return;
      case "/ui/api/events": {
        const port = (this.sse!.address() as AddressInfo).port;
        await route.continue({ url: `http://127.0.0.1:${port}/ui/api/events${url.search}` });
        return;
      }
      default:
        await route.fulfill({
          status: 404,
          json: { error: { code: "not_found", message: `no mock for ${url.pathname}` } },
        });
    }
  }
}

/** Collects console errors and page errors; tests assert there are none. */
export function watchConsole(page: Page): string[] {
  const errors: string[] = [];
  page.on("console", (m) => {
    if (m.type() === "error") errors.push(m.text());
  });
  page.on("pageerror", (e) => errors.push(e.message));
  return errors;
}

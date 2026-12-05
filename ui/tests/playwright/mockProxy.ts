// A mocked proxy for the Playwright component tests. page.route answers
// /ui/api/snapshot and /ui/api/health. /ui/api/events is continued to a small
// real HTTP server in the test process, because Chromium adds Last-Event-ID
// below the request interception layer (page.route never sees it); the server
// sees the real request. It plays a script, one SSE response per request, and
// records each request's URL and Last-Event-ID. In live mode the stream
// stays open after the script and the test pushes events as the demo
// controls are pressed (the PR script). POSTs to /ui/api/demo/ and the
// message and queue GETs are answered from the test's handlers.
import { createServer, type IncomingMessage, type Server, type ServerResponse } from "node:http";
import type { AddressInfo } from "node:net";
import type { Page, Route } from "@playwright/test";
import type { EventType, Health, MessageText, Queue, Snapshot } from "../../src/api/types";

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

/** A mocked answer to a POST: status and JSON body. */
export interface PostAnswer {
  status: number;
  json: unknown;
}

export class MockProxy {
  snapshots: Snapshot[] = [];
  health: Health | null = null;
  /** SSE responses in order; after the script, an idle stream (heartbeat only). */
  script: SseEvent[][] = [];
  /**
   * Live mode: after the script, keep the stream open and send what the test
   * pushes (push()), numbered on from `seq`. Off: the idle stream above.
   */
  live = false;
  /** The last seq sent; set it to the snapshot's seq before pushing. */
  seq = 0;
  /** POST /ui/api/demo/... answers, by path; every POST is recorded in `posts`. */
  onPost: (path: string, body: unknown) => PostAnswer | Promise<PostAnswer> = (path) => ({
    status: 404,
    json: { error: { code: "not_found", message: `no mock for POST ${path}` } },
  });
  readonly posts: { path: string; body: unknown }[] = [];
  /** GET /ui/api/messages/{id} and GET /ui/api/sessions/{id}/queue answers. */
  messages: Record<string, MessageText> = {};
  queues: Record<string, Queue> = {};
  /** When true, every /ui/api request fails as if the proxy were gone. */
  down = false;
  readonly eventsRequests: EventsRequest[] = [];
  snapshotCount = 0;
  private sse: Server | null = null;
  private open: ServerResponse[] = [];

  /** Live mode: sends events on every open stream, with ids `<epoch>.<seq>`. */
  push(epoch: string, events: { event: EventType; data: unknown }[]): void {
    let body = "";
    for (const e of events) {
      this.seq++;
      body += `id: ${epoch}.${this.seq}\nevent: ${e.event}\ndata: ${JSON.stringify(e.data)}\n\n`;
    }
    for (const res of this.open) res.write(body);
  }

  /** How many live streams are open. */
  get openStreams(): number {
    return this.open.length;
  }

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
    if (!next && this.live) {
      res.write("retry: 1000\n\n: hb\n\n");
      this.open.push(res);
      req.on("close", () => {
        this.open = this.open.filter((r) => r !== res);
      });
      return;
    }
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
        if (req.method() === "POST" && url.pathname.startsWith("/ui/api/demo/")) {
          const path = url.pathname.slice("/ui/api".length);
          const body: unknown = req.postDataJSON();
          this.posts.push({ path, body });
          const answer = await this.onPost(path, body);
          await route.fulfill({ status: answer.status, json: answer.json });
          return;
        }
        {
          const msg = /^\/ui\/api\/messages\/([^/]+)$/.exec(url.pathname);
          const queue = /^\/ui\/api\/sessions\/([^/]+)\/queue$/.exec(url.pathname);
          const found = msg
            ? this.messages[decodeURIComponent(msg[1])]
            : queue
              ? this.queues[decodeURIComponent(queue[1])]
              : undefined;
          if (found) {
            await route.fulfill({ json: found });
            return;
          }
        }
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

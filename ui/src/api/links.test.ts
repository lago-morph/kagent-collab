// unit: ui/grafana-links — Grafana link building from grafanaBaseUrl, and kagent UI links.
import { describe, expect, it } from "vitest";
import {
  componentLogsUrl,
  grafanaHome,
  grafanaTraceUrl,
  kagentAgentUrl,
  kagentSessionUrl,
  kagentUiBase,
  sessionLogsUrl,
} from "./links";

const decodeLeft = (url: string) => JSON.parse(decodeURIComponent(new URL(url).searchParams.get("left")!));

describe("unit: ui/grafana-links", () => {
  it("builds the Tempo trace link of observability.md", () => {
    const url = grafanaTraceUrl("http://localhost:3000/grafana", "4bf92f3577b34da6a3ce929d0e0e4736");
    expect(url.startsWith("http://localhost:3000/grafana/explore?left=")).toBe(true);
    expect(decodeLeft(url)).toEqual({
      datasource: "tempo",
      queries: [{ queryType: "traceql", query: "4bf92f3577b34da6a3ce929d0e0e4736" }],
    });
  });

  it("handles a trailing slash and the EC2 base", () => {
    expect(grafanaTraceUrl("https://demo.example/grafana/", "ab").startsWith("https://demo.example/grafana/explore?")).toBe(
      true,
    );
    expect(grafanaHome("http://localhost:3000/grafana")).toBe("http://localhost:3000/grafana/");
    expect(grafanaHome("http://localhost:3000/grafana/")).toBe("http://localhost:3000/grafana/");
  });

  it("gives no link without a trace ID or a base URL (trace pending)", () => {
    expect(grafanaTraceUrl("http://localhost:3000/grafana", "")).toBe("");
    expect(grafanaTraceUrl("", "ab")).toBe("");
  });

  it("links each footer item to its pod logs in Loki", () => {
    const url = componentLogsUrl("http://localhost:3000/grafana", "proxy");
    expect(decodeLeft(url)).toEqual({
      datasource: "loki",
      queries: [{ expr: '{k8s_namespace_name="kagent", k8s_pod_name=~"kagent-collab-.*"}' }],
    });
    expect(decodeLeft(componentLogsUrl("http://g", "telemetry")).queries[0].expr).toBe(
      '{k8s_namespace_name="observability"}',
    );
  });
});

describe("unit: ui/kagent-links", () => {
  const loc = (href: string) => {
    const u = new URL(href);
    return { protocol: u.protocol, hostname: u.hostname, port: u.port, origin: u.origin };
  };

  it("points at kagent-front's port-forward on the laptop, the same host on EC2", () => {
    expect(kagentUiBase(loc("http://localhost:8090/ui/system"))).toBe("http://localhost:8082");
    expect(kagentUiBase(loc("http://127.0.0.1:8090/ui/"))).toBe("http://127.0.0.1:8082");
    expect(kagentUiBase(loc("https://demo.example/ui/system"))).toBe("https://demo.example");
  });

  it("links an Agent to /agents/:namespace/:name", () => {
    expect(kagentAgentUrl("http://localhost:8082", "kagent/echo-a")).toBe("http://localhost:8082/agents/kagent/echo-a");
  });

  it("links a session to the kagent chat, /agents/:id/chat with the full UUID", () => {
    expect(kagentSessionUrl("http://localhost:8082/", "3f2a9c1e-0b7d-4e2a-9f10-6c1d2e3f4a5b")).toBe(
      "http://localhost:8082/agents/3f2a9c1e-0b7d-4e2a-9f10-6c1d2e3f4a5b/chat",
    );
  });

  it("builds the session logs query of observability.md", () => {
    const url = sessionLogsUrl("http://localhost:3000/grafana", "s-1");
    expect(decodeLeft(url)).toEqual({
      datasource: "loki",
      queries: [{ expr: '{service_name=~".+"} | json | gen_ai_conversation_id="s-1" or collab_session_id="s-1"' }],
    });
    expect(sessionLogsUrl("", "s-1")).toBe("");
  });
});

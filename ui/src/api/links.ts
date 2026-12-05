// Links out of the visualizer: Grafana deep links (observability.md
// "Grafana links") and kagent UI pages (ui-spec §2.4).
import type { AgentRef, HealthCheckName, SessionId, TraceId } from "./types";

function trimSlash(base: string): string {
  return base.replace(/\/+$/, "");
}

/** The Grafana home of the otel-lgtm stack ("Grafana ->" in the header). */
export function grafanaHome(grafanaBaseUrl: string): string {
  return `${trimSlash(grafanaBaseUrl)}/`;
}

function explore(grafanaBaseUrl: string, left: unknown): string {
  return `${trimSlash(grafanaBaseUrl)}/explore?left=${encodeURIComponent(JSON.stringify(left))}`;
}

/** A trace in Tempo. Empty when the trace ID is not known yet. */
export function grafanaTraceUrl(grafanaBaseUrl: string, traceId: TraceId): string {
  if (!grafanaBaseUrl || !traceId) return "";
  return explore(grafanaBaseUrl, {
    datasource: "tempo",
    queries: [{ queryType: "traceql", query: traceId }],
  });
}

/** A LogQL query in Loki. */
export function grafanaLogsUrl(grafanaBaseUrl: string, expr: string): string {
  if (!grafanaBaseUrl) return "";
  return explore(grafanaBaseUrl, { datasource: "loki", queries: [{ expr }] });
}

/** The footer's four health items (ui-spec §2.1); "telemetry" folds collector and otelLgtm. */
export type FooterItem = "proxy" | "controller" | "agentgateway" | "telemetry";
export const FOOTER_ITEMS: readonly FooterItem[] = ["proxy", "controller", "agentgateway", "telemetry"];
export const FOOTER_CHECKS: Record<FooterItem, readonly HealthCheckName[]> = {
  proxy: ["proxy"],
  controller: ["controller"],
  agentgateway: ["agentgateway"],
  telemetry: ["collector", "otelLgtm"],
};

/** Pod-log queries per footer item (observability.md pod logs form). */
const COMPONENT_LOGS: Record<FooterItem, string> = {
  proxy: '{k8s_namespace_name="kagent", k8s_pod_name=~"kagent-collab-.*"}',
  controller: '{k8s_namespace_name="kagent", k8s_pod_name=~"kagent-controller-.*"}',
  agentgateway: '{k8s_namespace_name="kagent", k8s_pod_name=~"kagent-edge-.*"}',
  telemetry: '{k8s_namespace_name="observability"}',
};

export function componentLogsUrl(grafanaBaseUrl: string, item: FooterItem): string {
  return grafanaLogsUrl(grafanaBaseUrl, COMPONENT_LOGS[item]);
}

/**
 * Where the kagent UI is, seen from this page. On EC2 the ALB serves the
 * kagent UI at `/` on the same host as `/ui` (deployment-spec 3.6). On the
 * laptop the port-forwards put the visualizer on :8090 and the kagent UI
 * (kagent-front) on :8082 (deployment-spec 2.11).
 */
export function kagentUiBase(loc: Pick<Location, "protocol" | "hostname" | "port" | "origin">): string {
  const local = loc.hostname === "localhost" || loc.hostname === "127.0.0.1";
  if (local && loc.port === "8090") return `${loc.protocol}//${loc.hostname}:8082`;
  return loc.origin;
}

/** kagent's Agent page, `/agents/:namespace/:name`. */
export function kagentAgentUrl(base: string, agent: AgentRef): string {
  const [ns, name] = splitRef(agent);
  return `${trimSlash(base)}/agents/${encodeURIComponent(ns)}/${encodeURIComponent(name)}`;
}

/** kagent's chat for one session, `/agents/:id/chat` with the full session UUID (ui-spec §2.4, §4.1). */
export function kagentSessionUrl(base: string, session: SessionId): string {
  return `${trimSlash(base)}/agents/${encodeURIComponent(session)}/chat`;
}

/** Grafana logs filtered to one session (observability.md "Grafana links", session logs). */
export function sessionLogsUrl(grafanaBaseUrl: string, session: SessionId): string {
  return grafanaLogsUrl(
    grafanaBaseUrl,
    `{service_name=~".+"} | json | gen_ai_conversation_id="${session}" or collab_session_id="${session}"`,
  );
}

/** "namespace/name" into its parts; a bare name gets namespace "". */
export function splitRef(ref: AgentRef): [string, string] {
  const i = ref.indexOf("/");
  return i < 0 ? ["", ref] : [ref.slice(0, i), ref.slice(i + 1)];
}

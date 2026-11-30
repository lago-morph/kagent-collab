// The System view (ui-spec §2.4): backends with health, the kagent Agent
// list linking to the kagent UI, collab objects, and the proxy's recent
// traces linking to Grafana. The only view in phase 0 (foundations).
import { useTheme } from "@emotion/react";
import { Skeleton } from "antd";
import { format } from "date-fns";
import { Activity, Bot, Boxes, ExternalLink, Server } from "lucide-react";
import { useMemo, type ReactNode } from "react";
import { grafanaTraceUrl, kagentAgentUrl, kagentUiBase, splitRef, type FooterItem } from "../../api/links";
import type { Primitive, RecentTrace } from "../../api/types";
import {
  footerItemState,
  selectBuild,
  selectCatalog,
  selectGrafanaBaseUrl,
  selectHealth,
  selectPolicy,
  selectRecentTraces,
  selectSessions,
} from "../../store/selectors";
import { useStore } from "../../store/store";
import { Pill } from "../Pill/Pill";

export function SystemView({ kagentBase }: { kagentBase?: string }) {
  const t = useTheme();
  return (
    <div
      data-testid="system-view"
      css={{
        display: "grid",
        gridTemplateColumns: "minmax(0, 1fr) minmax(0, 1.4fr)",
        gap: t.space(5),
        maxWidth: 1400,
        margin: "0 auto",
      }}
    >
      <Backends />
      <Agents kagentBase={kagentBase ?? kagentUiBase(window.location)} />
      <CollabObjects />
      <RecentTraces />
    </div>
  );
}

function Panel({ title, icon, testId, children }: { title: string; icon: ReactNode; testId: string; children: ReactNode }) {
  const t = useTheme();
  return (
    <section
      data-testid={testId}
      css={{
        background: t.color.surfaceCard,
        border: `1px solid ${t.color.border}`,
        borderRadius: t.radius.lg,
        padding: t.space(4),
        minHeight: 180,
      }}
    >
      <h2
        css={{
          margin: `0 0 ${t.space(3)}`,
          fontSize: 13,
          letterSpacing: "0.06em",
          textTransform: "uppercase",
          color: t.color.textMuted,
          display: "flex",
          alignItems: "center",
          gap: t.space(2),
        }}
      >
        {icon}
        {title}
      </h2>
      {children}
    </section>
  );
}

function Row({ children, testId, extra }: { children: ReactNode; testId?: string; extra?: Record<string, string> }) {
  const t = useTheme();
  return (
    <div
      data-testid={testId}
      {...extra}
      css={{
        display: "flex",
        alignItems: "center",
        gap: t.space(3),
        padding: `${t.space(2)} 0`,
        borderTop: `1px solid ${t.color.border}`,
        "&:first-of-type": { borderTop: "none" },
        fontSize: 14,
      }}
    >
      {children}
    </div>
  );
}

function Empty({ panel, children }: { panel: string; children: ReactNode }) {
  const t = useTheme();
  return (
    <p data-testid={`empty-${panel}`} css={{ color: t.color.textMuted, margin: 0, fontSize: 14 }}>
      {children}
    </p>
  );
}

function Muted({ children, mono }: { children: ReactNode; mono?: boolean }) {
  const t = useTheme();
  return <span css={{ color: t.color.textMuted, fontFamily: mono ? t.font.mono : undefined, fontSize: 13 }}>{children}</span>;
}

function OutLink({ href, children, testId }: { href: string; children: ReactNode; testId?: string }) {
  const t = useTheme();
  return (
    <a
      data-testid={testId}
      href={href}
      target="_blank"
      rel="noreferrer"
      css={{ color: t.color.primaryText, display: "inline-flex", alignItems: "center", gap: t.space(1), whiteSpace: "nowrap" }}
    >
      {children} <ExternalLink size={13} />
    </a>
  );
}

function Backends() {
  const t = useTheme();
  const health = useStore(selectHealth);
  const build = useStore(selectBuild);
  if (!health) {
    return (
      <Panel title="Backends" icon={<Server size={14} />} testId="system-backends">
        <Skeleton active paragraph={{ rows: 3 }} title={false} />
      </Panel>
    );
  }
  const rows: { item: FooterItem; note: ReactNode }[] = [
    { item: "proxy", note: build ? <Muted mono>build {build.proxy}</Muted> : null },
    { item: "controller", note: build ? <Muted mono>kagent {build.kagent}</Muted> : null },
    { item: "agentgateway", note: null },
    { item: "telemetry", note: <Muted>collector, Grafana</Muted> },
  ];
  return (
    <Panel title="Backends" icon={<Server size={14} />} testId="system-backends">
      {rows.map(({ item, note }) => {
        const { ok, detail } = footerItemState(health, item);
        return (
          <Row key={item} testId={`backend-${item}`} extra={{ "data-ok": String(ok) }}>
            <span css={{ width: 120 }}>{item}</span>
            <Pill tone={ok ? "success" : "danger"}>{ok ? "ok" : "down"}</Pill>
            {note}
            {detail && <span css={{ color: t.color.dangerText, fontSize: 13, overflowWrap: "anywhere" }}>{detail}</span>}
          </Row>
        );
      })}
    </Panel>
  );
}

function Agents({ kagentBase }: { kagentBase: string }) {
  const catalog = useStore(selectCatalog);
  const sessions = useStore(selectSessions);
  const counts = useMemo(() => {
    const m = new Map<string, number>();
    for (const s of sessions ?? []) m.set(s.agent, (m.get(s.agent) ?? 0) + 1);
    return m;
  }, [sessions]);
  return (
    <Panel title="Agents (kagent)" icon={<Bot size={14} />} testId="system-agents">
      {!catalog ? (
        <Skeleton active paragraph={{ rows: 3 }} title={false} />
      ) : catalog.agents.length === 0 ? (
        <Empty panel="agents">No Agents found in the cluster. Apply the demo Agents with make demo-up.</Empty>
      ) : (
        catalog.agents.map((ref) => {
          const [ns, name] = splitRef(ref);
          const n = counts.get(ref) ?? 0;
          return (
            <Row key={ref} testId={`agent-row-${name}`} extra={{ "data-agent": ref }}>
              <span css={{ flex: 1, minWidth: 0 }}>
                <Muted>{ns}/</Muted>
                {name}
              </span>
              <Muted>
                {n} {n === 1 ? "session" : "sessions"}
              </Muted>
              <OutLink href={kagentAgentUrl(kagentBase, ref)} testId="agent-link">
                kagent
              </OutLink>
            </Row>
          );
        })
      )}
    </Panel>
  );
}

const KIND_PRIMITIVE: Record<"Channel" | "KVStore" | "ObjectStore", Primitive> = {
  KVStore: "kv",
  Channel: "channel",
  ObjectStore: "object",
};

function CollabObjects() {
  const catalog = useStore(selectCatalog);
  const policy = useStore(selectPolicy);
  const objects = useMemo(() => {
    if (!catalog) return null;
    return [
      ...catalog.kvStores.map((name) => ({ kind: "KVStore" as const, name })),
      ...catalog.channels.map((c) => ({ kind: "Channel" as const, name: c.name })),
      ...catalog.objectStores.map((name) => ({ kind: "ObjectStore" as const, name })),
    ];
  }, [catalog]);
  return (
    <Panel title="Collab objects" icon={<Boxes size={14} />} testId="system-collab-objects">
      {!objects || !policy ? (
        <Skeleton active paragraph={{ rows: 2 }} title={false} />
      ) : objects.length === 0 ? (
        <Empty panel="collab-objects">
          No collab objects in the cluster yet. KVStores arrive in phase 2 (KV), Channels in phase 3 (channels) and
          ObjectStores in phase 5 (objects).
        </Empty>
      ) : (
        objects.map(({ kind, name }) => {
          const mode = policy[KIND_PRIMITIVE[kind]];
          return (
            <Row key={`${kind}/${name}`} testId={`collab-object-${kind.toLowerCase()}-${splitRef(name)[1]}`}>
              <Muted>{kind}</Muted>
              <span css={{ flex: 1 }}>{splitRef(name)[1]}</span>
              <Pill tone={mode === "enforce" ? "success" : "warning"}>{mode === "enforce" ? "enforced" : "open"}</Pill>
            </Row>
          );
        })
      )}
    </Panel>
  );
}

function RecentTraces() {
  const traces = useStore(selectRecentTraces);
  const grafana = useStore(selectGrafanaBaseUrl);
  const newestFirst = useMemo(() => (traces ? [...traces].reverse() : null), [traces]);
  return (
    <Panel title="Recent traces (proxy trace IDs)" icon={<Activity size={14} />} testId="system-recent-traces">
      {!newestFirst ? (
        <Skeleton active paragraph={{ rows: 3 }} title={false} />
      ) : newestFirst.length === 0 ? (
        <Empty panel="recent-traces">
          No traces yet. Each request through the proxy's external entry adds one here.
        </Empty>
      ) : (
        newestFirst.map((tr) => <TraceRow key={tr.traceId} trace={tr} grafana={grafana} />)
      )}
    </Panel>
  );
}

function TraceRow({ trace, grafana }: { trace: RecentTrace; grafana: string }) {
  const t = useTheme();
  const href = grafanaTraceUrl(grafana, trace.traceId);
  return (
    <Row testId={`trace-row-${trace.traceId}`} extra={{ "data-trace-id": trace.traceId }}>
      <Muted mono>{format(new Date(trace.start), "HH:mm:ss")}</Muted>
      <span css={{ flex: 1, minWidth: 0, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
        {trace.root}
      </span>
      {trace.error && <Pill tone="danger">error</Pill>}
      <Muted mono>{trace.traceId.slice(0, 8)}</Muted>
      {href ? (
        <OutLink href={href} testId="trace-link">
          Trace
        </OutLink>
      ) : (
        <span data-testid="trace-link" css={{ color: t.color.textMuted, fontSize: 13 }}>
          trace pending
        </span>
      )}
    </Row>
  );
}

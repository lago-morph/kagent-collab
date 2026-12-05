// The shell of every screen (ui-spec §2.1): header with tabs, policy badges,
// connection pill, Grafana link and theme toggle; the state banners
// (ui-spec §7); the footer with health, phase and build.
import { useTheme } from "@emotion/react";
import { Alert, Tabs } from "antd";
import { format } from "date-fns";
import { ExternalLink, Moon, ShieldCheck, Sun } from "lucide-react";
import type { ReactNode } from "react";
import { useLocation, useNavigate } from "react-router-dom";
import { componentLogsUrl, FOOTER_ITEMS, grafanaHome } from "../../api/links";
import type { Primitive } from "../../api/types";
import type { Connection } from "../../store/reducer";
import {
  footerItemState,
  PRIMITIVE_FROM_PHASE,
  selectBuild,
  selectConnection,
  selectGrafanaBaseUrl,
  selectHealth,
  selectLastContactAt,
  selectPhase,
  selectPolicy,
  telemetryDelayed,
} from "../../store/selectors";
import { useStore } from "../../store/store";
import { useThemeMode } from "../../theme/mode";
import { Pill, type PillTone } from "../Pill/Pill";

/**
 * The tabs and the first phase each shows in (ui-spec §6): System from
 * phase 0 (foundations), PR review from phase 1 (A2A). Incident response
 * joins in phase 3 (channels). A tab the phase does not support is hidden.
 */
const ALL_TABS = [
  { key: "pr", path: "/pr", label: "PR review", from: 1 },
  { key: "system", path: "/system", label: "System", from: 0 },
] as const;

const BADGE_LABEL: Record<Primitive, string> = { a2a: "A2A", kv: "KV", channel: "Channel", object: "Object" };
const BADGE_ORDER: Primitive[] = ["a2a", "kv", "channel", "object"];

const CONNECTION_PILL: Record<Connection, { tone: PillTone; text: string }> = {
  connecting: { tone: "warning", text: "Connecting…" },
  live: { tone: "success", text: "Live" },
  reconnecting: { tone: "warning", text: "Reconnecting…" },
  offline: { tone: "danger", text: "Offline" },
};

export function AppShell({ children }: { children: ReactNode }) {
  const t = useTheme();
  return (
    <div
      css={{
        minHeight: "100vh",
        display: "flex",
        flexDirection: "column",
        backgroundAttachment: "fixed",
        // The same wash kagent's shell paints (ui/src/components/Structure/AppLayout.tsx).
        backgroundImage: `radial-gradient(120% 90% at 100% 0%, ${t.color.primary}22 0%, ${t.color.primary}0D 35%, transparent 70%)`,
      }}
    >
      <Header />
      <Banners />
      <main css={{ flex: 1, padding: t.space(6) }}>{children}</main>
      <Footer />
    </div>
  );
}

function Header() {
  const t = useTheme();
  const nav = useNavigate();
  const loc = useLocation();
  const phase = useStore(selectPhase);
  const policy = useStore(selectPolicy);
  const connection = useStore(selectConnection);
  const health = useStore(selectHealth);
  const grafana = useStore(selectGrafanaBaseUrl);
  const { mode, toggle } = useThemeMode();
  const TABS = ALL_TABS.filter((tab) => tab.from <= (phase ?? 0));
  const active = TABS.find((tab) => loc.pathname.startsWith(tab.path))?.key ?? "system";
  const pill = CONNECTION_PILL[connection];

  return (
    <header
      css={{
        height: t.layout.headerHeight,
        background: t.color.bgElevated,
        borderBottom: `1px solid ${t.color.border}`,
        display: "flex",
        alignItems: "center",
        gap: t.space(6),
        padding: `0 ${t.space(5)}`,
      }}
    >
      <div css={{ display: "flex", alignItems: "center", gap: t.space(2), fontWeight: 600, fontSize: 16 }}>
        <span
          aria-hidden
          css={{
            width: 28,
            height: 28,
            borderRadius: t.radius.sm,
            background: t.color.primary,
            color: t.color.textOnPrimary,
            display: "grid",
            placeItems: "center",
            fontWeight: 700,
          }}
        >
          K
        </span>
        kagent-collab
      </div>
      <Tabs
        activeKey={active}
        onChange={(key) => nav(TABS.find((tab) => tab.key === key)?.path ?? "/system")}
        items={TABS.map((tab) => ({
          key: tab.key,
          label: <span data-testid={`tab-${tab.key}`}>{tab.label}</span>,
        }))}
        css={{ alignSelf: "stretch", ".ant-tabs-nav": { margin: 0, height: "100%" }, ".ant-tabs-nav::before": { display: "none" } }}
      />
      <div css={{ flex: 1 }} />
      {phase !== null && policy && (
        <div css={{ display: "flex", gap: t.space(2) }}>
          {BADGE_ORDER.filter((p) => phase >= PRIMITIVE_FROM_PHASE[p]).map((p) =>
            policy[p] === "enforce" ? (
              <Pill key={p} tone="success" icon={<ShieldCheck size={14} />} data-testid={`policy-badge-${p}`}>
                {BADGE_LABEL[p]}: enforced
              </Pill>
            ) : (
              <Pill key={p} tone="warning" data-testid={`policy-badge-${p}`}>
                {BADGE_LABEL[p]}: open
              </Pill>
            ),
          )}
        </div>
      )}
      {telemetryDelayed(health) && (
        <Pill tone="warning" data-testid="state-telemetry-delayed" title="Trace and log links may not resolve">
          Telemetry delayed
        </Pill>
      )}
      <Pill tone={pill.tone} data-testid="connection-status" data-state={connection}>
        <span
          aria-hidden
          css={{ width: 8, height: 8, borderRadius: 999, background: "currentColor", display: "inline-block" }}
        />
        {pill.text}
      </Pill>
      <a
        data-testid="grafana-link"
        href={grafana ? grafanaHome(grafana) : undefined}
        aria-disabled={!grafana}
        target="_blank"
        rel="noreferrer"
        css={{ display: "inline-flex", alignItems: "center", gap: t.space(1), color: t.color.primaryText }}
      >
        Grafana <ExternalLink size={14} />
      </a>
      <button
        type="button"
        data-testid="theme-toggle"
        data-mode={mode}
        onClick={toggle}
        title={mode === "dark" ? "Switch to light theme" : "Switch to dark theme"}
        aria-label={mode === "dark" ? "Switch to light theme" : "Switch to dark theme"}
        css={{
          background: "transparent",
          border: `1px solid ${t.color.borderStrong}`,
          borderRadius: t.radius.sm,
          color: t.color.text,
          width: 32,
          height: 32,
          display: "grid",
          placeItems: "center",
          cursor: "pointer",
        }}
      >
        {mode === "dark" ? <Moon size={16} /> : <Sun size={16} />}
      </button>
    </header>
  );
}

function Banners() {
  const t = useTheme();
  const connection = useStore(selectConnection);
  const lastContactAt = useStore(selectLastContactAt);
  if (connection === "offline") {
    const asOf = lastContactAt ? `, showing state as of ${format(lastContactAt, "HH:mm:ss")}` : "";
    return (
      <Alert
        data-testid="state-offline"
        type="error"
        banner
        css={{ padding: `${t.space(2)} ${t.space(5)}` }}
        title={`Offline${asOf}. Proxy unreachable; retrying.`}
      />
    );
  }
  if (connection === "reconnecting") {
    return (
      <Alert
        data-testid="state-reconnecting"
        type="warning"
        banner
        css={{ padding: `${t.space(2)} ${t.space(5)}` }}
        title="Reconnecting… live updates paused; the page catches up when the proxy answers."
      />
    );
  }
  return null;
}

function Footer() {
  const t = useTheme();
  const health = useStore(selectHealth);
  const grafana = useStore(selectGrafanaBaseUrl);
  const phase = useStore(selectPhase);
  const build = useStore(selectBuild);
  return (
    <footer
      css={{
        height: 28,
        display: "flex",
        alignItems: "center",
        gap: t.space(2),
        padding: `0 ${t.space(5)}`,
        borderTop: `1px solid ${t.color.border}`,
        color: t.color.textMuted,
        fontSize: 13,
      }}
    >
      {FOOTER_ITEMS.map((item, i) => {
        const { ok, detail } = footerItemState(health, item);
        const word = ok === null ? "…" : ok ? "ok" : "down";
        return (
          <span key={item} css={{ display: "inline-flex", gap: t.space(2) }}>
            {i > 0 && <span aria-hidden>·</span>}
            <a
              data-testid={`footer-health-${item}`}
              data-ok={ok === null ? undefined : String(ok)}
              href={grafana ? componentLogsUrl(grafana, item) : undefined}
              target="_blank"
              rel="noreferrer"
              title={detail || `${item} logs in Grafana`}
              css={{ color: ok === false ? t.color.dangerText : t.color.textMuted, fontWeight: ok === false ? 600 : 400 }}
            >
              {item} {word}
            </a>
          </span>
        );
      })}
      <span css={{ flex: 1 }} />
      <span data-testid="footer-build" css={{ fontFamily: t.font.mono }}>
        {phase !== null ? `phase ${phase}` : "phase …"} · build {build?.proxy || "…"}
      </span>
    </footer>
  );
}

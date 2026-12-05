// Small shared pieces of the scenario views: a titled panel in kagent's card
// look, muted text, an empty state and a "Trace ->" link (ui-spec §4.8).
import { useTheme } from "@emotion/react";
import { ExternalLink } from "lucide-react";
import type { ReactNode } from "react";
import { grafanaTraceUrl } from "../../api/links";
import type { TraceId } from "../../api/types";
import { selectGrafanaBaseUrl } from "../../store/selectors";
import { useStore } from "../../store/store";

export function Panel({
  title,
  icon,
  testId,
  extra,
  children,
  fill,
}: {
  title: ReactNode;
  icon: ReactNode;
  testId?: string;
  extra?: ReactNode;
  children: ReactNode;
  /** Stretch the body to the panel's height (for scrolling lists). */
  fill?: boolean;
}) {
  const t = useTheme();
  return (
    <section
      data-testid={testId}
      css={{
        background: t.color.surfaceCard,
        border: `1px solid ${t.color.border}`,
        borderRadius: t.radius.lg,
        padding: t.space(4),
        minWidth: 0,
        display: "flex",
        flexDirection: "column",
        minHeight: 0,
        ...(fill ? { height: "100%" } : {}),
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
          minHeight: 24,
        }}
      >
        {icon}
        <span css={{ flex: 1 }}>{title}</span>
        {extra}
      </h2>
      {children}
    </section>
  );
}

export function Muted({ children, mono }: { children: ReactNode; mono?: boolean }) {
  const t = useTheme();
  return (
    <span css={{ color: t.color.textMuted, fontFamily: mono ? t.font.mono : undefined, fontSize: 13 }}>{children}</span>
  );
}

export function Mono({ children, testId }: { children: ReactNode; testId?: string }) {
  const t = useTheme();
  return (
    <span data-testid={testId} css={{ fontFamily: t.font.mono, fontSize: 13 }}>
      {children}
    </span>
  );
}

export function EmptyState({ panel, children }: { panel: string; children: ReactNode }) {
  const t = useTheme();
  return (
    <p data-testid={`empty-${panel}`} css={{ color: t.color.textMuted, margin: 0, fontSize: 14 }}>
      {children}
    </p>
  );
}

/** A link out to Grafana, in a new tab. */
export function OutLink({ href, children, testId }: { href: string; children: ReactNode; testId?: string }) {
  const t = useTheme();
  return (
    <a
      data-testid={testId}
      href={href}
      target="_blank"
      rel="noreferrer"
      onClick={(e) => e.stopPropagation()}
      css={{
        color: t.color.primaryText,
        display: "inline-flex",
        alignItems: "center",
        gap: t.space(1),
        whiteSpace: "nowrap",
        fontSize: 13,
      }}
    >
      {children} <ExternalLink size={13} />
    </a>
  );
}

/** "Trace ->" to the trace in Grafana, or "trace pending" while the trace ID is unknown (ui-spec §4.8). */
export function TraceLink({ traceId, testId = "trace-link" }: { traceId: TraceId; testId?: string }) {
  const t = useTheme();
  const grafana = useStore(selectGrafanaBaseUrl);
  const href = grafanaTraceUrl(grafana, traceId);
  if (!href) {
    return (
      <span data-testid={testId} css={{ color: t.color.textMuted, fontSize: 13, whiteSpace: "nowrap" }}>
        trace pending
      </span>
    );
  }
  return (
    <OutLink href={href} testId={testId}>
      Trace
    </OutLink>
  );
}

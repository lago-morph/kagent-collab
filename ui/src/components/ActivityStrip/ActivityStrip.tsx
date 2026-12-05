// The activity strip (ui-spec §4.2, §4.6): one row per message through the
// proxy, newest at the top, with kind filters (phase 1: All, A2A) and a
// pause that freezes the rows while data keeps arriving ("n new"). A row
// click expands the full text the proxy kept (GET /ui/api/messages/{id});
// the caller envelope line is stripped from it and shown as the sender.
// Failed rows use the danger triple, loop-guard stops the warning triple.
import { useTheme } from "@emotion/react";
import { format } from "date-fns";
import { ArrowRightLeft, BellRing, CircleX, Gauge, Pause, Play, Reply } from "lucide-react";
import { useCallback, useMemo, useState } from "react";
import { ApiError, fetchMessage } from "../../api/client";
import { shortId, splitEnvelope, type Envelope } from "../../api/envelope";
import type { Edge } from "../../api/types";
import { selectActivityEdges, selectPrAgent, parsePrBody } from "../../store/selectors";
import { useStore } from "../../store/store";
import { endpointLabel, loopGuardText, targetLabel } from "../labels";
import { EmptyState, Panel, TraceLink } from "../Panel/Panel";
import { Pill } from "../Pill/Pill";

/** Filter chips per phase; Channel, KV, Objects and Denied join in later phases (ui-spec §4.6). */
export type ActivityFilter = "all" | "a2a";
const FILTERS: { key: ActivityFilter; label: string; match: (e: Edge) => boolean }[] = [
  { key: "all", label: "All", match: () => true },
  { key: "a2a", label: "A2A", match: (e) => e.kind === "send" || e.kind === "reply" },
];

type Detail = { state: "loading" } | { state: "ok"; envelope: Envelope | null; body: string } | { state: "error"; text: string };

export function ActivityStrip({ maxHeight = 320 }: { maxHeight?: number }) {
  const t = useTheme();
  const live = useStore(selectActivityEdges);
  const prAgent = useStore(selectPrAgent);
  const [filter, setFilter] = useState<ActivityFilter>("all");
  const [frozen, setFrozen] = useState<Set<string> | null>(null);
  const [open, setOpen] = useState<Record<string, Detail>>({});
  const [highlight, setHighlight] = useState<string | null>(null);

  const match = FILTERS.find((f) => f.key === filter)!.match;
  const rows = useMemo(
    () => live.filter((e) => match(e) && (!frozen || frozen.has(e.id))),
    [live, match, frozen],
  );
  const newCount = useMemo(() => (frozen ? live.filter((e) => !frozen.has(e.id)).length : 0), [live, frozen]);

  const toggle = useCallback(
    (e: Edge) => {
      if (e.kind === "reply" && e.inReplyTo) setHighlight(e.inReplyTo);
      if (open[e.id]) {
        setOpen(({ [e.id]: _gone, ...rest }) => rest);
        return;
      }
      setOpen((o) => ({ ...o, [e.id]: { state: "loading" } }));
      fetchMessage(e.id).then(
        (m) => setOpen((o) => (o[e.id] ? { ...o, [e.id]: { state: "ok", ...splitEnvelope(m.text) } } : o)),
        (err: unknown) => {
          const text =
            err instanceof ApiError && err.code === "not_found"
              ? "The proxy no longer keeps this message's text (it keeps the newest 2,000)."
              : `Could not load the full text: ${err instanceof Error ? err.message : String(err)}`;
          setOpen((o) => (o[e.id] ? { ...o, [e.id]: { state: "error", text } } : o));
        },
      );
    },
    [open],
  );

  const chip = (active: boolean) => ({
    height: 24,
    padding: `0 ${t.space(2)}`,
    borderRadius: 999,
    fontSize: 13,
    cursor: "pointer",
    border: `1px solid ${active ? t.color.primaryText : t.color.border}`,
    background: active ? t.color.accentBg : "transparent",
    color: active ? t.color.primaryText : t.color.textMuted,
  });

  return (
    <Panel
      title="Activity"
      icon={<ArrowRightLeft size={14} />}
      testId="activity-strip"
      extra={
        <span css={{ display: "inline-flex", gap: t.space(2), textTransform: "none", letterSpacing: 0 }}>
          {FILTERS.map((f) => (
            <button
              key={f.key}
              type="button"
              data-testid={`activity-filter-${f.key}`}
              aria-pressed={filter === f.key}
              onClick={() => setFilter(f.key)}
              css={chip(filter === f.key)}
            >
              {f.label}
            </button>
          ))}
          {frozen && newCount > 0 && (
            <button
              type="button"
              data-testid="activity-new-count"
              onClick={() => setFrozen(null)}
              css={{ ...chip(false), borderColor: t.color.infoBorder, background: t.color.infoBg, color: t.color.infoText }}
            >
              {newCount} new
            </button>
          )}
          <button
            type="button"
            data-testid="activity-pause"
            aria-pressed={!!frozen}
            title={frozen ? "Resume the feed" : "Pause the feed (data keeps arriving)"}
            onClick={() => setFrozen((f) => (f ? null : new Set(live.map((e) => e.id))))}
            css={{ ...chip(!!frozen), display: "inline-flex", alignItems: "center", gap: t.space(1) }}
          >
            {frozen ? <Play size={12} /> : <Pause size={12} />}
            {frozen ? "Resume" : "Pause"}
          </button>
        </span>
      }
    >
      {rows.length === 0 ? (
        <EmptyState panel="activity">
          {live.length === 0 ? "No messages yet. Every message through the proxy appears here." : "No rows match this filter."}
        </EmptyState>
      ) : (
        <div data-testid="activity-list" css={{ maxHeight, overflowY: "auto" }}>
          {rows.map((e) => (
            <ActivityRow
              key={e.id}
              edge={e}
              prAgent={prAgent}
              detail={open[e.id]}
              highlighted={highlight === e.id}
              onToggle={toggle}
            />
          ))}
        </div>
      )}
    </Panel>
  );
}

const KIND_ICON = { send: ArrowRightLeft, reply: Reply, channel: BellRing } as const;

function ActivityRow({
  edge: e,
  prAgent,
  detail,
  highlighted,
  onToggle,
}: {
  edge: Edge;
  prAgent: string | null;
  detail?: Detail;
  highlighted: boolean;
  onToggle: (e: Edge) => void;
}) {
  const t = useTheme();
  const Icon = KIND_ICON[e.kind];
  const preview = splitEnvelope(e.preview).body;
  const pr = e.kind === "send" && e.from.actor === "visualizer" ? parsePrBody(preview) : null;
  const tone = e.status === "failed" ? "danger" : e.status === "refused" ? "warning" : null;
  return (
    <div
      data-testid="activity-row"
      data-kind={e.kind}
      data-status={e.status}
      data-message-id={e.id}
      data-trace-id={e.traceId}
      data-highlighted={highlighted ? "true" : undefined}
      css={{
        borderTop: `1px solid ${t.color.border}`,
        "&:first-of-type": { borderTop: "none" },
        background: highlighted ? t.color.accentBg : tone ? t.color[`${tone}Bg`] : "transparent",
        borderLeft: tone ? `3px solid ${t.color[`${tone}Border`]}` : "3px solid transparent",
      }}
    >
      <div
        role="button"
        tabIndex={0}
        aria-expanded={!!detail}
        onClick={() => onToggle(e)}
        onKeyDown={(k) => {
          if (k.key === "Enter" || k.key === " ") onToggle(e);
        }}
        css={{
          display: "flex",
          alignItems: "center",
          gap: t.space(3),
          padding: `${t.space(1)} ${t.space(2)}`,
          cursor: "pointer",
          fontSize: 13,
          minWidth: 0,
        }}
      >
        <span css={{ fontFamily: t.font.mono, color: t.color.textMuted }}>{format(new Date(e.at), "HH:mm:ss")}</span>
        <Icon size={14} aria-label={e.kind} css={{ color: t.color.primaryText, flex: "none" }} />
        <span css={{ whiteSpace: "nowrap" }}>
          {endpointLabel(e.from)} <span css={{ color: t.color.textMuted }}>→</span> {targetLabel(e, prAgent)}
        </span>
        <span css={{ color: t.color.textMuted }}>{e.kind}</span>
        {pr && <span css={{ whiteSpace: "nowrap" }}>PR #{pr.pr} on repo {pr.repo}</span>}
        {e.kind === "reply" && e.inReplyTo && (
          <span css={{ color: t.color.textMuted, whiteSpace: "nowrap" }}>in reply to {shortId(e.inReplyTo)}</span>
        )}
        <span
          data-testid="activity-preview"
          css={{ flex: 1, minWidth: 0, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}
          title={preview}
        >
          {preview}
        </span>
        <StatusPill edge={e} />
        <TraceLink traceId={e.traceId} />
      </div>
      {detail && <RowDetail detail={detail} />}
    </div>
  );
}

function StatusPill({ edge: e }: { edge: Edge }) {
  switch (e.status) {
    case "refused":
      return (
        <Pill tone="warning" icon={<Gauge size={13} />} data-testid="activity-loop-guard">
          {e.loopGuard ? loopGuardText(e.loopGuard) : "Loop guard: not sent"}
        </Pill>
      );
    case "failed":
      return (
        <Pill tone="danger" icon={<CircleX size={13} />} data-testid="activity-failed">
          not delivered
        </Pill>
      );
    case "queued":
      return <Pill tone="info">{e.attempts > 0 ? `queued, retrying (${e.attempts})` : "queued"}</Pill>;
    case "delivered":
      return <Pill tone="muted">delivered</Pill>;
  }
}

function RowDetail({ detail }: { detail: Detail }) {
  const t = useTheme();
  const box = {
    margin: `0 ${t.space(2)} ${t.space(2)} ${t.space(8)}`,
    padding: t.space(2),
    background: t.color.bg,
    border: `1px solid ${t.color.border}`,
    borderRadius: t.radius.sm,
    fontSize: 13,
  };
  if (detail.state === "loading") {
    return (
      <div data-testid="activity-detail" css={{ ...box, color: t.color.textMuted }}>
        Loading the full text…
      </div>
    );
  }
  if (detail.state === "error") {
    return (
      <div data-testid="activity-detail" css={{ ...box, color: t.color.textMuted }}>
        {detail.text}
      </div>
    );
  }
  const env = detail.envelope;
  return (
    <div data-testid="activity-detail" css={box}>
      {env && (
        <div data-testid="activity-detail-sender" css={{ color: t.color.textMuted, marginBottom: t.space(1) }}>
          from{" "}
          <span css={{ color: t.color.text }}>
            {env.agent === "external" ? "external caller" : env.agent}
            {env.session !== "-" ? ` ${shortId(env.session)}` : ""}
          </span>{" "}
          · {env.kind} · message <span css={{ fontFamily: t.font.mono }}>{env.message}</span>
          {env.channel ? ` · channel ${env.channel}` : ""}
          {env.inReplyTo ? (
            <>
              {" "}
              · in reply to <span css={{ fontFamily: t.font.mono }}>{env.inReplyTo}</span>
            </>
          ) : null}
          {env.task ? ` · task ${env.task}` : ""}
        </div>
      )}
      <pre
        data-testid="activity-detail-text"
        css={{ margin: 0, whiteSpace: "pre-wrap", overflowWrap: "anywhere", fontFamily: t.font.mono, fontSize: 13 }}
      >
        {detail.body}
      </pre>
    </div>
  );
}

// The PR review view (ui-spec §2.2), from phase 1 (A2A): the controls, the
// repo -> session cache, the sessions of pr-reviewer as cards in fixed lanes
// (no graph canvas in phase 1, plans/phase-1.md §3), the reviews box and the
// activity strip. A click on a session opens the inspector.
import { useTheme } from "@emotion/react";
import { Skeleton } from "antd";
import { Bot, ChevronDown, ChevronRight, Database, MessageSquareText, Webhook } from "lucide-react";
import { useState } from "react";
import { kagentUiBase, splitRef } from "../../api/links";
import type { SessionId } from "../../api/types";
import {
  selectCaches,
  selectPrAgent,
  selectPrLanes,
  selectPrScenario,
  selectPrWork,
  selectReviews,
  type Lanes,
  type PrWork,
} from "../../store/selectors";
import { useStore } from "../../store/store";
import { ActivityStrip } from "../ActivityStrip/ActivityStrip";
import { CacheRows } from "../CacheRows/CacheRows";
import { DemoControls } from "../DemoControls/DemoControls";
import { creatorLabel } from "../labels";
import { EmptyState, Panel } from "../Panel/Panel";
import { ReviewBox } from "../ReviewBox/ReviewBox";
import { SessionCard } from "../SessionCard/SessionCard";
import { SessionInspector } from "../SessionInspector/SessionInspector";

export function PrView({ kagentBase }: { kagentBase?: string }) {
  const t = useTheme();
  const scenario = useStore(selectPrScenario);
  const caches = useStore(selectCaches);
  const lanes = useStore(selectPrLanes);
  const work = useStore(selectPrWork);
  const reviews = useStore(selectReviews);
  const [inspect, setInspect] = useState<SessionId | null>(null);

  if (!scenario || !caches || !lanes || !reviews) {
    return (
      <div data-testid="pr-view" css={{ display: "grid", gap: t.space(5), maxWidth: 1400, margin: "0 auto" }}>
        {[2, 4, 3].map((rows, i) => (
          <Panel key={i} title="" icon={null}>
            <Skeleton active paragraph={{ rows }} title={false} />
          </Panel>
        ))}
      </div>
    );
  }

  return (
    <div
      data-testid="pr-view"
      css={{
        display: "grid",
        gridTemplateColumns: "minmax(0, 1fr) minmax(0, 2fr)",
        gap: t.space(5),
        maxWidth: 1400,
        margin: "0 auto",
        alignItems: "start",
      }}
    >
      <div css={{ gridColumn: "1 / -1" }}>
        <Panel title="Controls" icon={<Webhook size={14} />} testId="pr-controls">
          <DemoControls repos={scenario.repos} />
        </Panel>
      </div>
      <Panel title="Repo → session cache" icon={<Database size={14} />} testId="pr-cache">
        <CacheRows repos={scenario.repos} caches={caches} work={work} onOpen={setInspect} />
      </Panel>
      <SessionsPanel agent={scenario.agent} lanes={lanes} work={work} onOpen={setInspect} />
      <div css={{ gridColumn: "1 / -1" }}>
        <Panel title="Reviews" icon={<MessageSquareText size={14} />} testId="pr-reviews">
          <ReviewBox reviews={reviews} />
        </Panel>
      </div>
      <div css={{ gridColumn: "1 / -1" }}>
        <ActivityStrip />
      </div>
      <SessionInspector
        sessionId={inspect}
        onClose={() => setInspect(null)}
        kagentBase={kagentBase ?? kagentUiBase(window.location)}
      />
    </div>
  );
}

/** One Agent group (ui-spec §4.1): its sessions in fixed lanes, the forgotten ones collapsed. */
function SessionsPanel({
  agent,
  lanes,
  work,
  onOpen,
}: {
  agent: string;
  lanes: Lanes;
  work: Map<SessionId, PrWork>;
  onOpen: (id: SessionId) => void;
}) {
  const t = useTheme();
  const prAgent = useStore(selectPrAgent);
  const [showEarlier, setShowEarlier] = useState(false);
  const [ns, name] = splitRef(agent);
  const card = (s: Lanes["current"][number], faded: boolean) => (
    <SessionCard
      key={s.id}
      session={s}
      work={work.get(s.id)}
      creator={creatorLabel(s, prAgent)}
      faded={faded}
      onOpen={onOpen}
    />
  );
  return (
    <Panel
      testId={`agent-group-${name}`}
      icon={<Bot size={14} />}
      title={
        <span css={{ textTransform: "none", letterSpacing: 0, fontSize: 14 }}>
          <span css={{ color: t.color.textMuted }}>Sessions: {ns}/</span>
          <span css={{ color: t.color.text }}>{name}</span>
        </span>
      }
    >
      <div css={{ display: "flex", flexDirection: "column", gap: t.space(2) }}>
        {lanes.current.length === 0 && (
          <EmptyState panel="sessions">
            No review sessions yet. Press <strong>New PR on repo A</strong> to play a webhook.
          </EmptyState>
        )}
        {lanes.current.map((s) => card(s, false))}
        {lanes.earlier.length > 0 && (
          <div data-testid="earlier-sessions" css={{ display: "flex", flexDirection: "column", gap: t.space(2) }}>
            <button
              type="button"
              data-testid="earlier-sessions-toggle"
              aria-expanded={showEarlier}
              onClick={() => setShowEarlier((v) => !v)}
              css={{
                alignSelf: "flex-start",
                display: "inline-flex",
                alignItems: "center",
                gap: t.space(1),
                background: "transparent",
                border: "none",
                padding: 0,
                color: t.color.textMuted,
                fontSize: 13,
                cursor: "pointer",
              }}
            >
              {showEarlier ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
              earlier sessions ({lanes.earlier.length})
            </button>
            {showEarlier && lanes.earlier.map((s) => card(s, true))}
          </div>
        )}
      </div>
    </Panel>
  );
}

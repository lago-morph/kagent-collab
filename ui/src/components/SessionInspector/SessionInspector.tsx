// The session inspector (ui-spec §4.1, antd Drawer on the right): full UUID
// with a copy button, Agent, creator, parent and depth, created time, state,
// the held queue items (GET /ui/api/sessions/{id}/queue), the turns, and the
// links "Open in kagent", "Trace" (latest turn) and "Logs" (Grafana logs
// filtered to the session). KV keys and object boxes join in phases 2 (KV)
// and 5 (objects).
import { useTheme } from "@emotion/react";
import { Drawer, Typography } from "antd";
import { format } from "date-fns";
import { type ReactNode, useEffect, useMemo, useState } from "react";
import { ApiError, fetchQueue } from "../../api/client";
import { shortId, splitEnvelope } from "../../api/envelope";
import { kagentSessionUrl, sessionLogsUrl } from "../../api/links";
import type { QueueItem, SessionId } from "../../api/types";
import { selectGrafanaBaseUrl, selectPrAgent, selectSession, selectTurns } from "../../store/selectors";
import { useStore } from "../../store/store";
import { creatorLabel, endpointLabel } from "../labels";
import { EmptyState, Mono, Muted, OutLink, TraceLink } from "../Panel/Panel";
import { QueueBadge } from "../QueueBadge/QueueBadge";

type QueueState = { state: "loading" } | { state: "ok"; items: QueueItem[] } | { state: "error"; text: string };

export function SessionInspector({
  sessionId,
  onClose,
  kagentBase,
}: {
  sessionId: SessionId | null;
  onClose: () => void;
  kagentBase: string;
}) {
  const t = useTheme();
  const session = useStore(useMemo(() => selectSession(sessionId), [sessionId]));
  const turnsAll = useStore(selectTurns);
  const prAgent = useStore(selectPrAgent);
  const grafana = useStore(selectGrafanaBaseUrl);
  const turns = useMemo(
    () => (turnsAll ?? []).filter((x) => x.session === sessionId).reverse(),
    [turnsAll, sessionId],
  );
  const [queue, setQueue] = useState<QueueState>({ state: "loading" });

  // Reload the held items when the inspector opens and whenever the count changes.
  const depth = session?.queueDepth;
  const retrying = session?.retrying;
  useEffect(() => {
    if (!sessionId) return;
    let live = true;
    setQueue({ state: "loading" });
    fetchQueue(sessionId).then(
      (q) => live && setQueue({ state: "ok", items: q.items }),
      (err: unknown) =>
        live &&
        setQueue({
          state: "error",
          text:
            err instanceof ApiError && err.code === "not_found"
              ? "The proxy does not know this session."
              : `Could not load the queue: ${err instanceof Error ? err.message : String(err)}`,
        }),
    );
    return () => {
      live = false;
    };
  }, [sessionId, depth, retrying]);

  const logs = sessionId ? sessionLogsUrl(grafana, sessionId) : "";
  return (
    <Drawer
      open={!!sessionId}
      onClose={onClose}
      placement="right"
      size={480}
      title={session ? `Session ${shortId(session.id)}` : "Session"}
    >
      <div data-testid="session-inspector" css={{ display: "flex", flexDirection: "column", gap: t.space(4) }}>
        {!session ? (
          <EmptyState panel="inspector">This session is not in the proxy's view (the proxy restarted?).</EmptyState>
        ) : (
          <>
            <dl
              css={{
                display: "grid",
                gridTemplateColumns: "110px minmax(0, 1fr)",
                gap: `${t.space(2)} ${t.space(3)}`,
                margin: 0,
                fontSize: 14,
                dt: { color: t.color.textMuted },
                dd: { margin: 0, minWidth: 0 },
              }}
            >
              <dt>UUID</dt>
              <dd>
                <Typography.Text
                  data-testid="inspector-uuid"
                  copyable={{ text: session.id }}
                  css={{ fontFamily: t.font.mono, fontSize: 13 }}
                >
                  {session.id}
                </Typography.Text>
              </dd>
              <dt>Name</dt>
              <dd>{session.name}</dd>
              <dt>Agent</dt>
              <dd data-testid="inspector-agent">{session.agent}</dd>
              <dt>Created by</dt>
              <dd data-testid="inspector-creator">{creatorLabel(session, prAgent)}</dd>
              <dt>Parent</dt>
              <dd data-testid="inspector-parent">
                {session.parentSessionId ? <Mono>{shortId(session.parentSessionId)}</Mono> : "none"}
                <Muted> · depth {session.depth}</Muted>
              </dd>
              <dt>Created</dt>
              <dd>{format(new Date(session.createdAt), "HH:mm:ss")}</dd>
              <dt>State</dt>
              <dd data-testid="inspector-state" css={{ display: "flex", gap: t.space(2), alignItems: "center" }}>
                {session.state}
                <QueueBadge count={session.queueDepth} retrying={session.retrying} />
              </dd>
            </dl>

            <div css={{ display: "flex", gap: t.space(4), flexWrap: "wrap" }}>
              <OutLink href={kagentSessionUrl(kagentBase, session.id)} testId="inspector-open-kagent">
                Open in kagent
              </OutLink>
              <TraceLink traceId={session.lastTraceId} testId="inspector-trace-link" />
              {logs ? (
                <OutLink href={logs} testId="inspector-logs-link">
                  Logs
                </OutLink>
              ) : (
                <span data-testid="inspector-logs-link">
                  <Muted>logs pending</Muted>
                </span>
              )}
            </div>

            <Section title={`Queue (${session.queueDepth})`} testId="inspector-queue">
              {queue.state === "loading" ? (
                <Muted>Loading…</Muted>
              ) : queue.state === "error" ? (
                <Muted>{queue.text}</Muted>
              ) : queue.items.length === 0 ? (
                <Muted>Nothing held for this session.</Muted>
              ) : (
                queue.items.map((q, i) => (
                  <div
                    key={q.messageId}
                    data-testid="inspector-queue-item"
                    data-message-id={q.messageId}
                    css={{ fontSize: 13, display: "flex", gap: t.space(2), alignItems: "baseline", minWidth: 0 }}
                  >
                    <Muted mono>{i + 1}.</Muted>
                    <span css={{ whiteSpace: "nowrap" }}>{endpointLabel(q.from)}</span>
                    <Muted>{q.kind}</Muted>
                    <span css={{ flex: 1, minWidth: 0, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
                      {splitEnvelope(q.preview).body}
                    </span>
                    {q.attempts > 0 && <Muted>retrying ({q.attempts})</Muted>}
                  </div>
                ))
              )}
            </Section>

            <Section title={`Turns (${turns.length})`} testId="inspector-turns">
              {turns.length === 0 ? (
                <Muted>No turns yet.</Muted>
              ) : (
                turns.map((x) => (
                  <div
                    key={x.taskId}
                    data-testid="inspector-turn"
                    css={{ fontSize: 13, display: "flex", gap: t.space(3), alignItems: "center" }}
                  >
                    <Muted mono>
                      {format(new Date(x.start), "HH:mm:ss")}
                      {x.end ? `–${format(new Date(x.end), "HH:mm:ss")}` : ""}
                    </Muted>
                    <span css={{ flex: 1 }}>{x.end ? x.state : "running"}</span>
                    <TraceLink traceId={x.traceId} />
                  </div>
                ))
              )}
            </Section>
          </>
        )}
      </div>
    </Drawer>
  );
}

function Section({ title, testId, children }: { title: string; testId: string; children: ReactNode }) {
  const t = useTheme();
  return (
    <section data-testid={testId} css={{ display: "flex", flexDirection: "column", gap: t.space(1) }}>
      <h3 css={{ margin: 0, fontSize: 13, color: t.color.textMuted, textTransform: "uppercase", letterSpacing: "0.06em" }}>
        {title}
      </h3>
      {children}
    </section>
  );
}

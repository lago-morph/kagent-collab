// One session (ui-spec §4.1, §2.2): short ID, readable name, state ring,
// queue badge, who created it, the PR it is handling and the PRs queued
// behind it. Fades in over 200 ms; click opens the inspector.
import { keyframes, useTheme } from "@emotion/react";
import { MessageSquare } from "lucide-react";
import { shortId } from "../../api/envelope";
import type { Session } from "../../api/types";
import type { PrWork } from "../../store/selectors";
import { QueueBadge } from "../QueueBadge/QueueBadge";

const fadeIn = keyframes({ from: { opacity: 0 }, to: { opacity: 1 } });
const pulse = keyframes({ "0%, 100%": { boxShadow: "0 0 0 2px var(--ring)" }, "50%": { boxShadow: "0 0 0 3px var(--ring)" } });

export function SessionCard({
  session,
  work,
  creator,
  faded,
  onOpen,
}: {
  session: Session;
  work?: PrWork;
  creator: string;
  faded?: boolean;
  onOpen?: (id: string) => void;
}) {
  const t = useTheme();
  const ring =
    session.state === "working"
      ? { border: `1px solid ${t.color.primaryText}`, ring: t.color.primaryText, anim: true }
      : session.state === "failed"
        ? { border: `1px solid ${t.color.dangerText}`, ring: t.color.dangerText, anim: false }
        : session.state === "starting"
          ? { border: `1px dashed ${t.color.borderStrong}`, ring: "", anim: false }
          : { border: `1px solid ${t.color.border}`, ring: "", anim: false };
  const handling = work?.handling;
  const queued = work?.queued ?? [];
  return (
    <div
      data-testid={`session-card-${session.id}`}
      data-state={session.state}
      role="button"
      tabIndex={0}
      onClick={() => onOpen?.(session.id)}
      onKeyDown={(e) => {
        if (e.key === "Enter" || e.key === " ") onOpen?.(session.id);
      }}
      style={{ ["--ring" as string]: ring.ring || "transparent" }}
      css={{
        background: t.color.bgElevated,
        border: ring.border,
        borderRadius: t.radius.md,
        padding: `${t.space(2)} ${t.space(3)}`,
        cursor: "pointer",
        opacity: faded ? 0.5 : 1,
        boxShadow: ring.ring ? `0 0 0 2px ${ring.ring}` : "none",
        animation: ring.anim ? `${fadeIn} 200ms ease-out, ${pulse} 2s ease-in-out 200ms infinite` : `${fadeIn} 200ms ease-out`,
        color: session.state === "starting" ? t.color.textMuted : t.color.text,
        display: "flex",
        flexDirection: "column",
        gap: t.space(1),
        fontSize: 14,
        "&:focus-visible": { outline: `2px solid ${t.color.primaryText}`, outlineOffset: 2 },
      }}
    >
      <div css={{ display: "flex", alignItems: "center", gap: t.space(2), minWidth: 0 }}>
        <MessageSquare size={14} aria-hidden />
        <span css={{ fontFamily: t.font.mono, fontSize: 13 }}>{shortId(session.id)}</span>
        <span
          title={session.name}
          css={{ flex: 1, minWidth: 0, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}
        >
          {session.name}
        </span>
        <span
          data-testid="session-state"
          data-state={session.state}
          css={{
            fontSize: 13,
            color:
              session.state === "working"
                ? t.color.primaryText
                : session.state === "failed"
                  ? t.color.dangerText
                  : t.color.textMuted,
          }}
        >
          {session.state}
        </span>
        <QueueBadge count={session.queueDepth} retrying={session.retrying} />
      </div>
      <div css={{ display: "flex", gap: t.space(3), flexWrap: "wrap", fontSize: 13, color: t.color.textMuted }}>
        <span data-testid="session-creator">by {creator}</span>
        <span data-testid="session-handling" data-pr={handling ? String(handling.pr) : ""}>
          handling: {handling ? `PR #${handling.pr}` : "none"}
        </span>
        {queued.length > 0 && (
          <span data-testid="session-queued" data-prs={queued.map((q) => q.pr).join(",")}>
            queued: {queued.map((q) => `#${q.pr}`).join(", ")}
          </span>
        )}
      </div>
    </div>
  );
}

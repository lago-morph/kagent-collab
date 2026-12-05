// The reviews box (ui-spec §2.2, §4.6): every review the proxy received,
// oldest first, newest at the bottom. A review is pr-reviewer's automatic
// reply to a PR request; its text is the reply's text parts joined by the
// proxy for display, rendered as markdown and otherwise unchanged. The box
// follows the newest entry unless the viewer has scrolled up; then a
// "Jump to latest" chip appears.
import { useTheme } from "@emotion/react";
import { format } from "date-fns";
import { ArrowDown } from "lucide-react";
import { useLayoutEffect, useRef, useState } from "react";
import { shortId } from "../../api/envelope";
import type { Review } from "../../api/types";
import { EmptyState, TraceLink } from "../Panel/Panel";
import { Markdown } from "./Markdown";

/** Closer than this to the bottom counts as "at the bottom". */
const STICK_PX = 24;

export function ReviewBox({ reviews, maxHeight = 360 }: { reviews: readonly Review[]; maxHeight?: number }) {
  const t = useTheme();
  const ref = useRef<HTMLDivElement>(null);
  const atBottom = useRef(true);
  const seen = useRef(reviews.length);
  const [unseen, setUnseen] = useState(false);

  const scrollToEnd = () => {
    const el = ref.current;
    if (el) el.scrollTop = el.scrollHeight;
    atBottom.current = true;
    setUnseen(false);
  };

  useLayoutEffect(() => {
    if (reviews.length === seen.current) return;
    const grew = reviews.length > seen.current;
    seen.current = reviews.length;
    if (!grew) return;
    if (atBottom.current) scrollToEnd();
    else setUnseen(true);
  }, [reviews.length]);

  useLayoutEffect(() => {
    scrollToEnd(); // start at the newest
  }, []);

  if (reviews.length === 0) return <EmptyState panel="reviews">Reviews appear here.</EmptyState>;

  return (
    <div css={{ position: "relative", minHeight: 0 }}>
      <div
        ref={ref}
        data-testid="review-list"
        onScroll={(e) => {
          const el = e.currentTarget;
          atBottom.current = el.scrollHeight - el.scrollTop - el.clientHeight < STICK_PX;
          if (atBottom.current) setUnseen(false);
        }}
        css={{ maxHeight, overflowY: "auto", display: "flex", flexDirection: "column", gap: t.space(2) }}
      >
        {reviews.map((r) => (
          <article
            key={r.id}
            data-testid={`review-item-${r.repo.toLowerCase()}-${r.pr}`}
            data-session-id={r.sessionId}
            data-trace-id={r.traceId}
            css={{
              borderTop: `1px solid ${t.color.border}`,
              paddingTop: t.space(2),
              "&:first-of-type": { borderTop: "none", paddingTop: 0 },
            }}
          >
            <header
              css={{ display: "flex", alignItems: "center", gap: t.space(3), fontSize: 13, color: t.color.textMuted }}
            >
              <span css={{ fontFamily: t.font.mono }}>{format(new Date(r.at), "HH:mm:ss")}</span>
              <span css={{ color: t.color.text }}>repo {r.repo}</span>
              <span css={{ color: t.color.text }}>PR #{r.pr}</span>
              <span data-testid="review-session" css={{ fontFamily: t.font.mono }}>
                {shortId(r.sessionId)}
              </span>
              <span css={{ flex: 1 }} />
              <TraceLink traceId={r.traceId} />
            </header>
            <Markdown text={r.text} testId="review-text" />
          </article>
        ))}
      </div>
      {unseen && (
        <button
          type="button"
          data-testid="review-jump-latest"
          onClick={scrollToEnd}
          css={{
            position: "absolute",
            bottom: t.space(2),
            left: "50%",
            transform: "translateX(-50%)",
            display: "inline-flex",
            alignItems: "center",
            gap: t.space(1),
            padding: `0 ${t.space(3)}`,
            height: 26,
            borderRadius: 999,
            border: `1px solid ${t.color.infoBorder}`,
            background: t.color.infoBg,
            color: t.color.infoText,
            fontSize: 13,
            cursor: "pointer",
          }}
        >
          <ArrowDown size={13} /> Jump to latest
        </button>
      )}
    </div>
  );
}

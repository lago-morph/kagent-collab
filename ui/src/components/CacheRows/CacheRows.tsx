// The repo -> session cache (ui-spec §2.2, §3.1). The cache lives in the
// proxy; this shows it. The element with `pr-cache-row-<repo>` holds exactly
// the short session ID or "(none yet)" (ui-spec §9.1).
import { useTheme } from "@emotion/react";
import { ArrowRight } from "lucide-react";
import { shortId } from "../../api/envelope";
import type { DemoCaches, SessionId } from "../../api/types";
import type { PrWork } from "../../store/selectors";

export function CacheRows({
  repos,
  caches,
  work,
  onOpen,
}: {
  repos: readonly string[];
  caches: DemoCaches;
  work: Map<SessionId, PrWork>;
  onOpen?: (id: SessionId) => void;
}) {
  const t = useTheme();
  return (
    <div css={{ display: "flex", flexDirection: "column", gap: t.space(2) }}>
      {repos.map((repo) => {
        const id = caches.repos[repo] ?? null;
        const n = id ? (work.get(id)?.all.filter((r) => r.repo === repo).length ?? 0) : 0;
        return (
          <div key={repo} css={{ display: "flex", alignItems: "center", gap: t.space(2), fontSize: 14 }}>
            <span css={{ width: 56 }}>repo {repo}</span>
            <ArrowRight size={14} aria-hidden css={{ color: t.color.textMuted }} />
            {id ? (
              <button
                type="button"
                data-testid={`pr-cache-row-${repo.toLowerCase()}`}
                data-session-id={id}
                onClick={() => onOpen?.(id)}
                title={`${id}: open the inspector`}
                css={{
                  fontFamily: t.font.mono,
                  fontSize: 13,
                  color: t.color.primaryText,
                  background: "transparent",
                  border: "none",
                  padding: 0,
                  cursor: "pointer",
                }}
              >
                {shortId(id)}
              </button>
            ) : (
              <span
                data-testid={`pr-cache-row-${repo.toLowerCase()}`}
                data-session-id=""
                css={{ color: t.color.textMuted, fontSize: 13 }}
              >
                (none yet)
              </span>
            )}
            {id && (
              <span css={{ color: t.color.textMuted, fontSize: 13 }}>
                ({n} {n === 1 ? "PR" : "PRs"})
              </span>
            )}
          </div>
        );
      })}
    </div>
  );
}

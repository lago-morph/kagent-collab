// A session's queue count (ui-spec §4.3): "q 0" muted, "q n" in the info
// triple when n > 0, and a "retrying" dot while the proxy retries a busy
// session (about every 3 s).
import { keyframes, useTheme } from "@emotion/react";
import { ListOrdered } from "lucide-react";
import { Pill } from "../Pill/Pill";

export function QueueBadge({ count, retrying }: { count: number; retrying: boolean }) {
  const t = useTheme();
  return (
    <Pill
      tone={count > 0 ? "info" : "muted"}
      icon={<ListOrdered size={13} />}
      data-testid="session-queue-count"
      data-count={String(count)}
      title={count > 0 ? `${count} held in the proxy's queue for this session` : "nothing queued"}
    >
      q {count}
      {retrying && (
        <span
          data-testid="session-retrying"
          title="retrying: the session was busy; the proxy tries again about every 3 s"
          aria-label="retrying"
          css={{
            width: 7,
            height: 7,
            borderRadius: 999,
            background: t.color.infoText,
            display: "inline-block",
            animation: `${retryBlink} 1.5s ease-in-out infinite`,
          }}
        />
      )}
    </Pill>
  );
}

const retryBlink = keyframes({ "0%, 100%": { opacity: 1 }, "50%": { opacity: 0.3 } });

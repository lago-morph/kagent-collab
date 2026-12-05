// The PR scenario's controls (ui-spec §3, §3.1): the visualizer plays the
// webhook handler. Each button posts to the proxy's demo-control endpoint
// and shows a spinner until the proxy accepts the request (not until the
// agent finishes), then a toast with the trace ID. A busy target is not an
// error: the PR queues and the toast says so. No optimistic updates: the
// view changes only from events.
import { useTheme } from "@emotion/react";
import { App, Button, Tooltip } from "antd";
import { Eraser, GitPullRequest } from "lucide-react";
import { useState, type ReactNode } from "react";
import { postDemoPr, postForgetSessions } from "../../api/client";
import { splitRef } from "../../api/links";
import type { Repo } from "../../api/types";
import {
  footerItemState,
  selectConnection,
  selectHealth,
  selectPrAgent,
  selectPrQueuesBusy,
} from "../../store/selectors";
import { useStore } from "../../store/store";
import { errorText, FORGET_DISABLED_TIP, sentText } from "./text";

function Toast({ text, traceId }: { text: string; traceId: string }) {
  const t = useTheme();
  return (
    <span data-testid="demo-toast" data-trace-id={traceId}>
      {text}
      {traceId && (
        <span css={{ fontFamily: t.font.mono, fontSize: 13, color: t.color.textMuted }}> · trace {traceId}</span>
      )}
    </span>
  );
}

export function DemoControls({ repos }: { repos: readonly string[] }) {
  const t = useTheme();
  const { message } = App.useApp();
  const agent = useStore(selectPrAgent);
  const busy = useStore(selectPrQueuesBusy);
  const connection = useStore(selectConnection);
  const health = useStore(selectHealth);
  const [inFlight, setInFlight] = useState<Record<string, boolean>>({});
  const agentName = agent ? splitRef(agent)[1] : "pr-reviewer";

  const offline = connection === "offline";
  const controllerDown = footerItemState(health, "controller").ok === false;
  const sendBlocked = offline ? "proxy unreachable" : controllerDown ? "controller unreachable" : "";

  const run = async (key: string, fn: () => Promise<void>) => {
    setInFlight((f) => ({ ...f, [key]: true }));
    try {
      await fn();
    } catch (err) {
      message.error({ content: <span data-testid="demo-error">{errorText(err, agentName)}</span> });
    } finally {
      setInFlight((f) => ({ ...f, [key]: false }));
    }
  };

  const newPr = (repo: Repo) =>
    run(`pr-${repo}`, async () => {
      const r = await postDemoPr(repo);
      message.success({ content: <Toast text={sentText(r)} traceId={r.traceId} /> });
    });

  const forget = () =>
    run("forget", async () => {
      await postForgetSessions("pr");
      message.success({
        content: <Toast text="Forgot the PR sessions: the next PR creates a new session" traceId="" />,
      });
    });

  const forgetTip = busy ? FORGET_DISABLED_TIP : sendBlocked;
  return (
    <div css={{ display: "flex", alignItems: "center", gap: t.space(3), flexWrap: "wrap" }}>
      <span css={{ color: t.color.textMuted, fontSize: 13, width: 120 }}>Webhook handler</span>
      {repos.map((repo) => (
        <WithTip key={repo} tip={sendBlocked}>
          <Button
            data-testid={`pr-new-pr-${repo.toLowerCase()}`}
            icon={<GitPullRequest size={14} />}
            loading={!!inFlight[`pr-${repo}`]}
            disabled={!!sendBlocked || !!inFlight[`pr-${repo}`]}
            onClick={() => void newPr(repo as Repo)}
          >
            New PR on repo {repo}
          </Button>
        </WithTip>
      ))}
      <span css={{ flex: 1 }} />
      <WithTip tip={forgetTip}>
        <Button
          data-testid="pr-forget-sessions"
          icon={<Eraser size={14} />}
          loading={!!inFlight.forget}
          disabled={!!forgetTip || !!inFlight.forget}
          onClick={() => void forget()}
        >
          Forget sessions
        </Button>
      </WithTip>
    </div>
  );
}

/** antd tooltips need a wrapper to show on a disabled button. */
function WithTip({ tip, children }: { tip: string; children: ReactNode }) {
  if (!tip) return <>{children}</>;
  return (
    <Tooltip title={tip}>
      <span data-testid="control-tooltip" data-tip={tip} css={{ display: "inline-block" }}>
        {children}
      </span>
    </Tooltip>
  );
}

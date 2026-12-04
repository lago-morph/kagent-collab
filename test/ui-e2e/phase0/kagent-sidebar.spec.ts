// ui-e2e: P0/kagent-sidebar (plans/phase-0.md T15, identity.md e2e, the
// deployment-spec 4 trusted-proxy check): a session the proxy creates through
// its external entry, as the owner, shows in the kagent UI's sidebar, opened
// through kagent-front (which injects the same owner token), with its
// readable name <agent>-<first 8 characters of collab.message_id>.
import path from "node:path";
import { expect, KAGENT_UI_URL, sendExternal, SHOT_DIR, test } from "../lib/live";

test("ui-e2e: P0/kagent-sidebar", async ({ page, request }) => {
  const sent = await sendExternal(request, "kagent/echo-b", "Say hello in one short line.");
  const readable = `echo-b-${sent.messageId.slice(0, 8)}`;

  await page.goto(`${KAGENT_UI_URL}/agents/kagent/echo-b`);
  const sidebar = page.getByTestId("chat-sessions-list");
  await expect(sidebar).toBeVisible();
  const entry = sidebar.getByTestId(`chat-session-${sent.sessionId}`);
  await expect(entry).toBeVisible();
  await expect(entry).toContainText(readable);
  await expect(entry).toHaveAttribute("href", `/agents/${sent.sessionId}/chat`);
  await page.screenshot({ path: path.join(SHOT_DIR, "kagent-sidebar.png") });
});

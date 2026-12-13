// The Approvals view of the main window: all items of the approval queue,
// oldest first, with the same buttons as the approval window. Desktops
// with no tray icon need it, and it also lists the alerts that the
// approval window does not show. The buttons stay disabled for 750 ms
// after the list changes, so that a click does not hit an item that has
// just moved.

import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Page } from "../../components/Page.tsx";
import { navigate, pathFor } from "../../lib/router.ts";
import type { ScreenProps } from "../../routes.tsx";
import { ApprovalCard, useNow } from "../approval/ApprovalCard.tsx";
import { countApprovals, listKey } from "../approval/model.ts";
import { useActions } from "../approval/useActions.ts";
import { useArm } from "../approval/useArm.ts";
import { useQueue } from "../approval/useQueue.ts";

/** summaryOf returns the line under the title. */
export function summaryOf(approvals: number, others: number): string {
  const a = approvals === 0 ? "No approvals wait" : approvals === 1 ? "1 approval waits" : `${approvals} approvals wait`;
  if (others === 0) {
    return `${a}.`;
  }
  return others === 1 ? `${a}. 1 alert or login page.` : `${a}. ${others} alerts or login pages.`;
}

export default function ApprovalsScreen(_props: ScreenProps) {
  const { queue, loaded, error, reload } = useQueue();
  const items = queue.items ?? [];
  const armed = useArm(listKey(items));
  const now = useNow();
  const { run, busy, failure, clearFailure } = useActions(reload, {
    networkTab: async (it) => navigate(pathFor("/sandboxes/:id/:tab", { id: it.sandbox, tab: "network" })),
  });
  const approvals = countApprovals(queue);
  return (
    <Page
      title="Approvals"
      testId="screen-approvals"
      subtitle={loaded ? summaryOf(approvals, items.length - approvals) : "Loading the approvals…"}
      actions={
        <button type="button" className="btn" onClick={() => reload()}>
          Refresh
        </button>
      }
    >
      {loaded && !queue.tray ? (
        <div className="note info" role="status" data-testid="no-tray-note">
          <p>
            Your desktop shows no tray icon for Sandpit. The approvals show here
            {queue.notifications ? " and in notifications" : ""}. When you close this window, Sandpit keeps running. To
            show the window again, start Sandpit again.
          </p>
        </div>
      ) : null}
      {error ? <ErrorNote error={error} title="Cannot load the approvals" /> : null}
      {failure ? <ErrorNote error={failure.error} title={failure.title} onDismiss={clearFailure} /> : null}
      {loaded && items.length === 0 ? (
        <p className="empty" data-testid="approvals-empty">
          No approvals wait.
        </p>
      ) : null}
      <div className="approval-list" data-armed={armed ? "true" : "false"}>
        {items.map((it) => (
          <ApprovalCard key={it.id} item={it} armed={armed} busy={busy === it.id} now={now} onAction={(b) => void run(it, b)} />
        ))}
      </div>
    </Page>
  );
}

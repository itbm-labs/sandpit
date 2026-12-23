// The approval window: a small window on top of the other windows. The
// Go side shows it when an item of the window arrives (an approval, a
// credential-misuse alert or a login page), and hides it when no such
// item waits. The window shows the number of the other items above the
// oldest item.
//
// The buttons stay disabled for 750 ms after the window shows, after the
// page becomes visible and after the top item changes. Escape denies the
// top approval, or dismisses the top alert or login page. The Go side
// refuses an allow in the same short time, as a second check.

import { useEffect, useLayoutEffect } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { pathFor } from "../../lib/router.ts";
import { AppService } from "../../lib/services.ts";
import type { ScreenProps } from "../../routes.tsx";
import { ApprovalCard, useNow } from "./ApprovalCard.tsx";
import { escapeButton, windowItems } from "./model.ts";
import { useActions } from "./useActions.ts";
import { useArm } from "./useArm.ts";
import { useQueue } from "./useQueue.ts";

export default function ApprovalScreen(_props: ScreenProps) {
  const { queue, loaded, error, reload } = useQueue();
  const items = windowItems(queue);
  const top = items.length > 0 ? items[0] : null;
  const armed = useArm(`${top?.id ?? ""}|${queue.shown}`);
  const now = useNow();
  const { run, busy, failure, clearFailure } = useActions(reload, {
    networkTab: (it) => AppService.ShowMain(pathFor("/sandboxes/:id/:tab", { id: it.sandbox, tab: "network" })),
  });

  useEffect(() => {
    document.title = "Approval - Sandpit";
  }, []);

  // A layout effect runs before the window shows the new state. So Escape
  // works from the moment that the buttons show enabled.
  useLayoutEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || e.repeat || !top || !armed || busy !== null) {
        return;
      }
      e.preventDefault();
      void run(top, escapeButton(top));
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [top, armed, busy, run]);

  const others = items.length - 1;
  return (
    <section className="approval-window" data-testid="screen-approval" data-armed={armed ? "true" : "false"}>
      {failure ? <ErrorNote error={failure.error} title={failure.title} onDismiss={clearFailure} /> : null}
      {error ? <ErrorNote error={error} title="Cannot load the approvals" /> : null}
      {others > 0 ? (
        <p className="muted" data-testid="approval-more">
          {others === 1 ? "1 more item waits." : `${others} more items wait.`}
        </p>
      ) : null}
      {top ? (
        <ApprovalCard key={top.id} item={top} armed={armed} busy={busy === top.id} now={now} onAction={(b) => void run(top, b)} autoFocus />
      ) : (
        <p className="empty" data-testid="approval-empty">
          {loaded ? "No approvals wait." : "Loading the approvals…"}
        </p>
      )}
    </section>
  );
}

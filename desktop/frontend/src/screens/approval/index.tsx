// The approval window: a small window on top of the other windows. The
// Go side shows it when an item of the window arrives (an approval, a
// credential-misuse alert or a login page), and hides it when no such
// item waits. The window shows the oldest item. Above its buttons it shows
// how many other items wait, with a button that denies all requests of the
// same sandbox. An allow for more than one request is only in the Approvals
// view, because this window does not show their hosts.
//
// The window has the height of its content (useFit), and the buttons are
// always in view: only the part above them scrolls.
//
// The buttons stay disabled for 750 ms after the window shows, after the
// page becomes visible and after the top item changes. Escape denies the
// top approval, or dismisses the top alert or login page. The Go side
// refuses an allow in the same short time, as a second check.

import { useEffect, useLayoutEffect, useRef } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { attempt } from "../../lib/call.ts";
import { pathFor } from "../../lib/router.ts";
import { AppService } from "../../lib/services.ts";
import type { ScreenProps } from "../../routes.tsx";
import { ApprovalCard, useNow } from "./ApprovalCard.tsx";
import { atLimit, denyTogether, escapeButton, windowItems } from "./model.ts";
import { useActions } from "./useActions.ts";
import { useArm } from "./useArm.ts";
import { useFit } from "./useFit.ts";
import { useQueue } from "./useQueue.ts";

export default function ApprovalScreen(_props: ScreenProps) {
  const { queue, loaded, error, reload } = useQueue();
  const items = windowItems(queue);
  const top = items.length > 0 ? items[0] : null;
  const key = `${top?.id ?? ""}|${queue.shown}`;
  const armed = useArm(key);
  const now = useNow();
  const { run, answerAll, busy, failure, clearFailure } = useActions(reload, {
    networkTab: (it) => AppService.ShowMain(pathFor("/sandboxes/:id/:tab", { id: it.sandbox, tab: "network" })),
  });
  const body = useRef<HTMLDivElement>(null);
  const fit = useFit(body, `${key}|${failure?.title ?? ""}|${error?.message ?? ""}`);

  useEffect(() => {
    document.title = "Approval - Sandpit";
  }, []);

  const topBusy = top !== null && busy.has(top.id);
  // A layout effect runs before the window shows the new state. So Escape
  // works from the moment that the buttons show enabled.
  useLayoutEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || e.repeat || !top || !armed || topBusy) {
        return;
      }
      e.preventDefault();
      void run(top, escapeButton(top));
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [top, armed, topBusy, run]);

  const others = items.length - 1;
  const same = top ? items.filter((it) => it.sandbox === top.sandbox) : [];
  const deny = denyTogether(same);
  return (
    <section className="approval-window" data-testid="screen-approval" data-armed={armed ? "true" : "false"}>
      {failure ? <ErrorNote error={failure.error} title={failure.title} onDismiss={clearFailure} /> : null}
      {error ? <ErrorNote error={error} title="Cannot load the approvals" /> : null}
      {top ? (
        <ApprovalCard
          key={top.id}
          item={top}
          armed={armed}
          busy={topBusy}
          now={now}
          onAction={(b) => void run(top, b)}
          heading="h1"
          bodyRef={body}
          onFold={fit}
          autoFocus
          extra={
            others > 0 ? (
              <div className="approval-others">
                {atLimit(same, queue.limit) ? (
                  <span className="approval-limit" data-testid="approval-limit">
                    Sandpit denies more requests of this sandbox until you answer.
                  </span>
                ) : null}
                <span data-testid="approval-more">{others === 1 ? "1 more item waits." : `${others} more items wait.`}</span>
                <span className="approval-others-buttons">
                  {deny.length > 0 ? (
                    <button
                      type="button"
                      className="btn small danger"
                      disabled={!armed || topBusy}
                      onClick={() => void answerAll(deny, "deny")}
                      title="Deny each request of this sandbox that waits"
                      data-testid="approval-deny-all"
                    >
                      Deny all {deny.length}
                    </button>
                  ) : null}
                  <button type="button" className="btn small" onClick={() => void attempt(AppService.ShowMain("/approvals"))} data-testid="approval-show-all">
                    Show all
                  </button>
                </span>
              </div>
            ) : null
          }
        />
      ) : (
        <h1 className="empty" data-testid="approval-empty">
          {loaded ? "No approvals wait." : "Loading the approvals…"}
        </h1>
      )}
    </section>
  );
}

// The Approvals view of the main window: all items of the approval queue,
// with the same buttons as the approval window. Desktops with no tray icon
// need it, and it also lists the alerts that the approval window does not
// show. The items of a sandbox are together, oldest first, with buttons that
// answer all requests of the sandbox.
//
// Each card arms on its own: its buttons stay disabled for 750 ms after the
// card shows or moves, so that a click does not hit an item that has just
// taken the place of another one. A new item goes to the end of its group,
// and the cards before it stay enabled.
//
// With approvals off, no sandbox asks, and the list stays empty. The screen
// then says so and offers to turn the approvals on (ApprovalsOff.tsx).

import { useId, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Page } from "../../components/Page.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { plural } from "../../lib/format.ts";
import { href, navigate, pathFor } from "../../lib/router.ts";
import type { ApprovalItem } from "../../lib/services.ts";
import { cleanText } from "../../lib/text.ts";
import type { ScreenProps } from "../../routes.tsx";
import { ApprovalCard, useNow } from "../approval/ApprovalCard.tsx";
import { allowTogether, atLimit, countApprovals, denyTogether, type Group, groupItems } from "../approval/model.ts";
import { type Actions, useActions } from "../approval/useActions.ts";
import { useArm } from "../approval/useArm.ts";
import { useQueue } from "../approval/useQueue.ts";
import { ApprovalsOff, useApprovalSettings } from "./ApprovalsOff.tsx";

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
  const now = useNow();
  const actions = useActions(reload, {
    networkTab: async (it) => navigate(pathFor("/sandboxes/:id/:tab", { id: it.sandbox, tab: "network" })),
  });
  const { failure, clearFailure } = actions;
  const approvals = countApprovals(queue);
  const settings = useApprovalSettings();
  const off = settings.current !== null && !settings.current.enabled;

  // The groups keep their order until they are empty.
  const [order, setOrder] = useState<readonly string[]>([]);
  const groups = groupItems(items, order);
  if (groups.length !== order.length || groups.some((g, i) => g.sandbox !== order[i])) {
    setOrder(groups.map((g) => g.sandbox));
  }
  // The place of a group on the screen changes with the notes above the list
  // and with the groups before it.
  const top = `${error ? "error" : ""}|${failure?.title ?? ""}|${off}|${loaded && !queue.tray}`;
  const place = (n: number) => [top, ...groups.slice(0, n).map((g) => groupKey(g, queue.limit))].join("\n");
  return (
    <Page
      title="Approvals"
      testId="screen-approvals"
      subtitle={!loaded ? "Loading the approvals…" : off && items.length === 0 ? "Approvals are off." : summaryOf(approvals, items.length - approvals)}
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
      {off ? <ApprovalsOff settings={settings} /> : null}
      {loaded && items.length === 0 && !off ? (
        <div className="empty" data-testid="approvals-empty">
          <p>No approvals wait. When a sandbox connects to a host that no rule allows, the question shows here.</p>
          <a className="btn" href={href("/policy")}>
            Open the network policy
          </a>
        </div>
      ) : null}
      <div className="approval-list">
        {groups.map((g, i) => (
          <SandboxGroup key={g.sandbox} group={g} place={place(i)} limit={queue.limit} now={now} actions={actions} />
        ))}
      </div>
    </Page>
  );
}

// groupKey has what decides the height of a group: its items and its note.
function groupKey(g: Group, limit: number): string {
  return `${g.items.map((it) => it.id).join(" ")}|${atLimit(g.items, limit)}`;
}

interface SandboxGroupProps {
  group: Group;
  /** place is the key of everything above the group. */
  place: string;
  /** limit is the most requests of one sandbox that the daemon keeps. */
  limit: number;
  now: number;
  actions: Actions;
}

function SandboxGroup({ group, place, limit, now, actions }: SandboxGroupProps) {
  const { sandbox, items } = group;
  const id = useId();
  const deny = denyTogether(items);
  const allow = allowTogether(items);
  // An allow for all is for the hosts that show: a new request disables it
  // for a moment. A deny for all is safe for a new request too.
  const denyArmed = useArm(`${place}|deny`);
  const allowArmed = useArm(`${place}|allow ${allow.map((it) => it.id).join(" ")}`);
  const busy = (list: readonly ApprovalItem[]) => list.some((it) => actions.busy.has(it.id));
  const full = atLimit(items, limit);
  const network = sandbox === "" ? "" : href(pathFor("/sandboxes/:id/:tab", { id: sandbox, tab: "network" }));
  return (
    <section className="approval-group" aria-labelledby={id} data-testid="approval-group" data-sandbox={cleanText(sandbox, 64)}>
      <div className="approval-group-head">
        <h2 id={id}>
          {sandbox === "" ? (
            "No sandbox"
          ) : (
            <a href={href(pathFor("/sandboxes/:id", { id: sandbox }))}>
              <Untrusted value={sandbox} max={64} />
            </a>
          )}
        </h2>
        <span className="muted">{plural(items.length, "item", "items")}</span>
        <span className="approval-group-buttons">
          {allow.length > 0 ? (
            <button
              type="button"
              className="btn small"
              disabled={!allowArmed || busy(allow)}
              onClick={() => void actions.answerAll(allow, "allow")}
              title="Allow each connection of this list for this sandbox. Sandpit adds a rule for each host."
              data-testid="approvals-allow-all"
            >
              Allow all {allow.length} connections for this sandbox
            </button>
          ) : null}
          {deny.length > 0 ? (
            <button
              type="button"
              className="btn small danger"
              disabled={!denyArmed || busy(deny)}
              onClick={() => void actions.answerAll(deny, "deny")}
              title="Deny each request of this sandbox that waits"
              data-testid="approvals-deny-all"
            >
              Deny all {deny.length}
            </button>
          ) : null}
        </span>
      </div>
      {full ? (
        <div className="note warn" role="status" data-testid="approvals-limit">
          <p>
            {limit} requests of this sandbox wait. Sandpit keeps no more than {limit} for each sandbox, and denies each new request until you
            answer.{network ? " The denied requests are in the " : ""}
            {network ? <a href={network}>network tab</a> : null}
            {network ? "." : ""}
          </p>
        </div>
      ) : null}
      {items.map((it, i) => (
        <QueueCard
          key={it.id}
          item={it}
          place={[place, full, ...items.slice(0, i + 1).map((x) => x.id)].join("\n")}
          now={now}
          busy={actions.busy.has(it.id)}
          onAction={(b) => void actions.run(it, b)}
        />
      ))}
    </section>
  );
}

interface QueueCardProps {
  item: ApprovalItem;
  /** place is the key of everything above the card, and of the card. */
  place: string;
  now: number;
  busy: boolean;
  onAction: Parameters<typeof ApprovalCard>[0]["onAction"];
}

function QueueCard({ place, ...card }: QueueCardProps) {
  return <ApprovalCard {...card} armed={useArm(place)} />;
}

// <Nav> is the sidebar of the main window: the button of the command
// palette, the screens, the number of agents and of approvals that wait for
// the user, and the state of the daemon. In a narrow window it has only the icons (app.css).

import { useCallback, useState } from "react";
import { useDaemon } from "../lib/daemon.ts";
import { EventTypes, useEvents } from "../lib/events.ts";
import { plural } from "../lib/format.ts";
import { usePoll } from "../lib/poll.ts";
import { href } from "../lib/router.ts";
import { ApprovalService, SandboxService } from "../lib/services.ts";
import { ariaMod, keyText, modKey, Screens } from "../lib/shortcuts.ts";
import { navRoutes, type RouteDef, type ScreenName } from "../routes.tsx";
import { agentWaits } from "./AgentBadge.tsx";
import { Icon, type IconName } from "./Icon.tsx";
import { Untrusted } from "./Untrusted.tsx";

export interface NavProps {
  /** active is the route of the screen that shows. */
  active: RouteDef | null;
  appVersion: string;
  /** onFind opens the command palette, and onHelp the list of the shortcuts. */
  onFind: () => void;
  onHelp: () => void;
}

const icons: Partial<Record<ScreenName, IconName>> = {
  sandboxes: "box",
  tasks: "tasks",
  history: "clock",
  usage: "chart",
  policy: "globe",
  approvals: "shield",
  secrets: "key",
  mcp: "plug",
  templates: "layers",
  kits: "case",
  settings: "sliders",
};

/** ApprovalPoll is the interval of the checks of the approvals and of the agents in milliseconds. */
export const ApprovalPoll = 15000;

/** useAgentsWaiting returns the number of agents that wait for the user. */
function useAgentsWaiting(connected: boolean): number {
  const [waiting, setWaiting] = useState(0);
  const load = useCallback(async () => {
    try {
      const list = await SandboxService.List();
      setWaiting((list ?? []).filter((r) => agentWaits(r.sandbox)).length);
    } catch {
      setWaiting(0);
    }
  }, []);
  const refresh = usePoll(load, ApprovalPoll, connected);
  useEvents({ types: [EventTypes.agentState, EventTypes.sandboxState] }, refresh, refresh);
  return connected ? waiting : 0;
}

/** keyOf returns the last key of the shortcut of a screen, or "". index is its place in the sidebar. */
function keyOf(r: RouteDef, index: number): string {
  return r.screen === "settings" ? "," : index < Screens ? String(index + 1) : "";
}

function Badge({ count, label, testId }: { count: number; label: string; testId: string }) {
  return count > 0 ? (
    <span className="nav-badge" role="img" aria-label={label} title={label} data-testid={testId}>
      {count > 99 ? "99+" : count}
    </span>
  ) : null;
}

export function Nav({ active, appVersion, onFind, onHelp }: NavProps) {
  const d = useDaemon();
  const [waiting, setWaiting] = useState(0);
  const load = useCallback(async () => {
    try {
      const list = await ApprovalService.List();
      setWaiting(list?.length ?? 0);
    } catch {
      setWaiting(0);
    }
  }, []);
  const refresh = usePoll(load, ApprovalPoll, d.connected);
  useEvents({ types: [EventTypes.approvalRequested, EventTypes.approvalResolved] }, refresh, refresh);
  const agents = useAgentsWaiting(d.connected);
  const state = d.known ? (d.connected ? "Daemon connected" : "Daemon not reachable") : "Connecting…";
  return (
    <nav className="sidebar" aria-label="Screens">
      <div className="brand">Sandpit</div>
      <button type="button" className="nav-find" onClick={onFind} title={`Find (${keyText([modKey(), "K"])})`} aria-keyshortcuts={`${ariaMod()}+K`} data-testid="nav-find">
        <Icon name="search" />
        <span className="nav-label">Find</span>
        <kbd aria-hidden="true">{keyText([modKey(), "K"])}</kbd>
      </button>
      {navRoutes().map((r, i) => {
        const k = keyOf(r, i);
        return (
          <a
            key={r.pattern}
            className="nav-link"
            href={href(r.pattern)}
            title={k ? `${r.nav} (${keyText([modKey(), k])})` : r.nav}
            aria-keyshortcuts={k ? `${ariaMod()}+${k}` : undefined}
            aria-current={active?.screen === r.screen ? "page" : active?.under === r.screen ? "true" : undefined}
            data-testid={`nav-${r.screen}`}
          >
            <Icon name={icons[r.screen] ?? "box"} />
            <span className="nav-label">{r.nav}</span>
            {r.screen === "sandboxes" ? <Badge count={agents} label={`${plural(agents, "agent waits", "agents wait")} for you`} testId="agents-badge" /> : null}
            {r.screen === "approvals" ? <Badge count={d.connected ? waiting : 0} label={`${waiting} waiting`} testId="approvals-badge" /> : null}
          </a>
        );
      })}
      <div className="sidebar-foot" data-testid="daemon-status">
        <span title={state}>
          <span className={`dot ${d.known ? (d.connected ? "ok" : "bad") : ""}`} aria-hidden="true" />
          <span className="foot-text">{state}</span>
        </span>
        {d.connected && d.version ? (
          <span className="foot-text">
            Daemon <Untrusted value={d.version} max={40} />
          </span>
        ) : null}
        {appVersion ? (
          <span className="foot-text">
            App <Untrusted value={appVersion} max={40} />
          </span>
        ) : null}
        <button type="button" className="link-button nav-help" onClick={onHelp} title="Keyboard shortcuts (?)" aria-keyshortcuts="?">
          <Icon name="help" />
          <span className="foot-text">Keyboard shortcuts</span>
        </button>
      </div>
    </nav>
  );
}

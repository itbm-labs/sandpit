// <Nav> is the sidebar of the main window: the button of the command
// palette, the screens, the number of approvals that wait, and the state of
// the daemon. In a narrow window it has only the icons (app.css).

import { useCallback, useState } from "react";
import { useDaemon } from "../lib/daemon.ts";
import { EventTypes, useEvents } from "../lib/events.ts";
import { usePoll } from "../lib/poll.ts";
import { href } from "../lib/router.ts";
import { ApprovalService } from "../lib/services.ts";
import { ariaMod, keyText, modKey } from "../lib/shortcuts.ts";
import { navRoutes, type RouteDef, type ScreenName } from "../routes.tsx";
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
  policy: "globe",
  approvals: "shield",
  secrets: "key",
  mcp: "plug",
  templates: "layers",
  kits: "case",
  settings: "sliders",
};

/** ApprovalPoll is the interval of the approvals check in milliseconds. */
export const ApprovalPoll = 15000;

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
  const state = d.known ? (d.connected ? "Daemon connected" : "Daemon not reachable") : "Connecting…";
  return (
    <nav className="sidebar" aria-label="Screens">
      <div className="brand">Sandpit</div>
      <button type="button" className="nav-find" onClick={onFind} title={`Find (${keyText([modKey(), "K"])})`} aria-keyshortcuts={`${ariaMod()}+K`} data-testid="nav-find">
        <Icon name="search" />
        <span className="nav-label">Find</span>
        <kbd aria-hidden="true">{keyText([modKey(), "K"])}</kbd>
      </button>
      {navRoutes().map((r, i) => (
        <a
          key={r.pattern}
          className="nav-link"
          href={href(r.pattern)}
          title={`${r.nav} (${keyText([modKey(), String(i + 1)])})`}
          aria-keyshortcuts={`${ariaMod()}+${i + 1}`}
          aria-current={active?.screen === r.screen ? "page" : active?.under === r.screen ? "true" : undefined}
          data-testid={`nav-${r.screen}`}
        >
          <Icon name={icons[r.screen] ?? "box"} />
          <span className="nav-label">{r.nav}</span>
          {r.screen === "approvals" && waiting > 0 ? (
            <span className="nav-badge" aria-label={`${waiting} waiting`} data-testid="approvals-badge">
              {waiting > 99 ? "99+" : waiting}
            </span>
          ) : null}
        </a>
      ))}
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

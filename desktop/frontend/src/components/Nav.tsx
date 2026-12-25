// <Nav> is the sidebar of the main window: the button of the command
// palette, the screens, the number of approvals that wait, and the state of
// the daemon.

import { useCallback, useState } from "react";
import { useDaemon } from "../lib/daemon.ts";
import { EventTypes, useEvents } from "../lib/events.ts";
import { usePoll } from "../lib/poll.ts";
import { href } from "../lib/router.ts";
import { ApprovalService } from "../lib/services.ts";
import { ariaMod, keyText, modKey } from "../lib/shortcuts.ts";
import { navRoutes, type RouteDef } from "../routes.tsx";
import { Untrusted } from "./Untrusted.tsx";

export interface NavProps {
  /** active is the route of the screen that shows. */
  active: RouteDef | null;
  appVersion: string;
  /** onFind opens the command palette, and onHelp the list of the shortcuts. */
  onFind: () => void;
  onHelp: () => void;
}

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
  return (
    <nav className="sidebar" aria-label="Screens">
      <div className="brand">Sandpit</div>
      <button type="button" className="nav-find" onClick={onFind} aria-keyshortcuts={`${ariaMod()}+K`} data-testid="nav-find">
        Find
        <kbd aria-hidden="true">{keyText([modKey(), "K"])}</kbd>
      </button>
      {navRoutes().map((r, i) => (
        <a
          key={r.pattern}
          className="nav-link"
          href={href(r.pattern)}
          title={keyText([modKey(), String(i + 1)])}
          aria-keyshortcuts={`${ariaMod()}+${i + 1}`}
          aria-current={active?.screen === r.screen ? "page" : active?.under === r.screen ? "true" : undefined}
          data-testid={`nav-${r.screen}`}
        >
          <span>{r.nav}</span>
          {r.screen === "approvals" && waiting > 0 ? (
            <span className="nav-badge" aria-label={`${waiting} waiting`} data-testid="approvals-badge">
              {waiting > 99 ? "99+" : waiting}
            </span>
          ) : null}
        </a>
      ))}
      <div className="sidebar-foot" data-testid="daemon-status">
        <span>
          <span className={`dot ${d.known ? (d.connected ? "ok" : "bad") : ""}`} aria-hidden="true" />
          {d.known ? (d.connected ? "Daemon connected" : "Daemon not reachable") : "Connecting…"}
        </span>
        {d.connected && d.version ? (
          <span>
            Daemon <Untrusted value={d.version} max={40} />
          </span>
        ) : null}
        {appVersion ? (
          <span>
            App <Untrusted value={appVersion} max={40} />
          </span>
        ) : null}
        <button type="button" className="link-button" onClick={onHelp} aria-keyshortcuts="?">
          Keyboard shortcuts
        </button>
      </div>
    </nav>
  );
}

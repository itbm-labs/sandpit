// <Nav> is the sidebar of the main window: the screens, the number of
// approvals that wait, and the state of the daemon.

import { useCallback, useState } from "react";
import { useDaemon } from "../lib/daemon.ts";
import { EventTypes, useEvents } from "../lib/events.ts";
import { usePoll } from "../lib/poll.ts";
import { href } from "../lib/router.ts";
import { ApprovalService } from "../lib/services.ts";
import { navRoutes, type RouteDef } from "../routes.tsx";
import { Untrusted } from "./Untrusted.tsx";

export interface NavProps {
  /** active is the route of the screen that shows. */
  active: RouteDef | null;
  appVersion: string;
}

/** ApprovalPoll is the interval of the approvals check in milliseconds. */
export const ApprovalPoll = 15000;

export function Nav({ active, appVersion }: NavProps) {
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
      {navRoutes().map((r) => (
        <a
          key={r.pattern}
          className="nav-link"
          href={href(r.pattern)}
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
      </div>
    </nav>
  );
}

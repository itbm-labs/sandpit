// <DaemonBanner> shows over a screen that keeps its content while the app
// cannot reach the daemon. Start runs SystemService.StartDaemon: the
// service manager, or sandpitd. A screen with no content yet shows
// <NoDaemon> in place of the banner.

import { checkDaemon, startDaemon, useDaemon } from "../lib/daemon.ts";
import { Limits } from "../lib/text.ts";
import { Untrusted } from "./Untrusted.tsx";

export function DaemonBanner() {
  const d = useDaemon();
  if (!d.known || d.connected) {
    return null;
  }
  const text = d.startError ? d.startError.message : d.error;
  return (
    <div className="note warn banner" role="status" data-testid="daemon-banner">
      <div>
        <p>
          <strong>{d.starting ? "Sandpit starts the daemon…" : d.startError ? "The Sandpit daemon did not start." : "The app cannot reach the Sandpit daemon."}</strong>
        </p>
        {d.starting ? null : (
          <p className="hint">{text ? <Untrusted value={text} max={Limits.message} /> : "Start the daemon to see and manage your sandboxes."}</p>
        )}
        {!d.starting && d.startError?.hint ? (
          <p className="hint">
            <Untrusted value={d.startError.hint} max={Limits.message} />
          </p>
        ) : null}
      </div>
      <div className="toolbar">
        <button type="button" className="btn" onClick={() => void checkDaemon()} disabled={d.starting}>
          Check again
        </button>
        <button type="button" className="btn primary" disabled={d.starting} onClick={() => void startDaemon()}>
          {d.starting ? "Starting…" : "Start the daemon"}
        </button>
      </div>
    </div>
  );
}

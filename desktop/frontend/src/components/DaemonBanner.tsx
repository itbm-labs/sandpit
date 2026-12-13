// <DaemonBanner> shows while the app cannot reach the daemon. Start runs
// SystemService.StartDaemon: the service manager, or sandpitd.

import { useEffect, useState } from "react";
import { checkDaemon, startDaemon, useDaemon } from "../lib/daemon.ts";
import { Limits } from "../lib/text.ts";
import { Untrusted } from "./Untrusted.tsx";

export function DaemonBanner() {
  const d = useDaemon();
  const [failed, setFailed] = useState("");
  // The error of a failed start is old when the daemon answers again, so
  // a later banner shows the new cause.
  useEffect(() => {
    if (d.connected) {
      setFailed("");
    }
  }, [d.connected]);
  if (!d.known || d.connected) {
    return null;
  }
  return (
    <div className="note warn banner" role="status" data-testid="daemon-banner">
      <div>
        <p>
          <strong>The app cannot reach the Sandpit daemon.</strong>
        </p>
        <p className="hint">
          {failed ? (
            <Untrusted value={failed} max={Limits.message} />
          ) : d.error ? (
            <Untrusted value={d.error} max={Limits.message} />
          ) : (
            "Start the daemon to see and manage your sandboxes."
          )}
        </p>
      </div>
      <div className="toolbar">
        <button type="button" className="btn" onClick={() => void checkDaemon()} disabled={d.starting}>
          Try again
        </button>
        <button
          type="button"
          className="btn primary"
          disabled={d.starting}
          onClick={async () => {
            setFailed("");
            setFailed(await startDaemon());
          }}
        >
          {d.starting ? "Starting…" : "Start the daemon"}
        </button>
      </div>
    </div>
  );
}

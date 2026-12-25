// <NoDaemon> takes the place of a screen while the daemon does not answer
// and the screen has nothing to show. It tells that the app starts the
// daemon, or why the start failed, and what to do next. It goes away when
// the daemon answers.

import { useEffect } from "react";
import { checkDaemon, startDaemon, useDaemon } from "../lib/daemon.ts";
import { href } from "../lib/router.ts";
import { Limits } from "../lib/text.ts";
import { ErrorNote } from "./ErrorNote.tsx";
import { ProgressBar } from "./ProgressBar.tsx";
import { Untrusted } from "./Untrusted.tsx";

export function NoDaemon() {
  const d = useDaemon();
  const title = d.starting ? "Starting the daemon…" : d.startError ? "The daemon did not start" : "The daemon does not run";
  useEffect(() => {
    document.title = `${title} - Sandpit`;
  }, [title]);
  return (
    <section className="no-daemon" data-testid="no-daemon" data-state={d.starting ? "starting" : d.startError ? "failed" : "down"} aria-labelledby="no-daemon-title">
      <div className="no-daemon-box">
        <div role="status">
          <h1 id="no-daemon-title">{title}</h1>
        </div>
        {d.starting ? (
          <>
            <p>The daemon runs your sandboxes in the background. The start takes some seconds.</p>
            <ProgressBar percent={null} label="Start the daemon" />
          </>
        ) : (
          <>
            <p>The daemon runs your sandboxes in the background. Sandpit needs it to show and to make sandboxes.</p>
            {d.startError ? <ErrorNote error={d.startError} title="Cannot start the daemon" /> : null}
            <div className="toolbar">
              <button type="button" className="btn primary" onClick={() => void startDaemon()}>
                {d.startError ? "Try again" : "Start the daemon"}
              </button>
              <button type="button" className="btn" onClick={() => void checkDaemon()}>
                Check again
              </button>
            </div>
            {d.startError ? (
              <p>
                To find the cause, <a href={href("/settings/doctor")}>check this computer</a> or{" "}
                <a href={href("/settings/log")}>open the daemon log</a>.
              </p>
            ) : d.error ? (
              <p className="muted">
                <Untrusted value={d.error} max={Limits.message} />
              </p>
            ) : null}
          </>
        )}
      </div>
    </section>
  );
}

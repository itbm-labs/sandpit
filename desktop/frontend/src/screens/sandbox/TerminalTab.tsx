// The Terminal tab: an xterm.js terminal on the attach stream of a
// command session (see lib/terminal.ts). The session is the agent session
// of the sandbox or a login shell.
//
// The output comes from the guest. xterm.js shows it as text in its own
// elements, never as HTML. The terminal has no clipboard addon (so a
// command cannot read or set the clipboard with OSC 52) and no web links
// addon (so plain text never becomes a link). A command can still make an
// OSC 8 link: the link handler opens only an https link, and only through
// AppService.OpenURL, which asks the user in a native dialog first.

import { FitAddon } from "@xterm/addon-fit";
import { Terminal } from "@xterm/xterm";
import "@xterm/xterm/css/xterm.css";
import { useEffect, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Menu } from "../../components/Menu.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { type AppError, Codes, toAppError } from "../../lib/errors.ts";
import { type api, AppService, TerminalService } from "../../lib/services.ts";
import {
  AttachSession,
  binaryToBytes,
  cleanTitle,
  httpsLink,
  Scrollback,
  type SessionState,
  type Signal,
  type StateDetail,
  StreamName,
} from "../../lib/terminal.ts";
import { isRunning, TerminalKinds } from "./model.ts";

export interface TerminalTabProps {
  sandbox: api.Sandbox;
  /** busy tells that a start or stop of the sandbox has not ended. */
  busy: boolean;
  /** onStart starts the sandbox. */
  onStart: () => void;
}

type Kind = "agent" | "shell";

interface Status {
  state: SessionState;
  detail: StateDetail;
}

const signalItems: ReadonlyArray<{ sig: Signal; label: string }> = [
  { sig: "SIGINT", label: "Interrupt (SIGINT)" },
  { sig: "SIGTERM", label: "Terminate (SIGTERM)" },
  { sig: "SIGHUP", label: "Hang up (SIGHUP)" },
];

// The terminal has its own dark colours in both themes, as most terminals
// do.
const theme = {
  background: "#11151c",
  foreground: "#e5e8ee",
  cursor: "#e5e8ee",
  selectionBackground: "#3a4a66",
};

function statusText(st: Status, kind: Kind): string {
  switch (st.state) {
    case "idle":
    case "connecting":
      return "Connecting…";
    case "open":
      return kind === "agent" ? "Connected to the agent session." : "Connected to a shell.";
    case "exited":
      return st.detail.code === null || st.detail.code === undefined
        ? "The command ended."
        : `The command ended with exit code ${st.detail.code}.`;
    case "closed":
      return "The terminal is not connected. The command keeps running in the sandbox.";
    case "failed":
      return "The terminal is not connected.";
  }
}

export function TerminalTab({ sandbox, busy, onStart }: TerminalTabProps) {
  const box = useRef<HTMLDivElement>(null);
  const termRef = useRef<Terminal | null>(null);
  const sessRef = useRef<AttachSession | null>(null);
  const linkRef = useRef<(text: string) => void>(() => undefined);
  const [kind, setKind] = useState<Kind>("agent");
  const [wanted, setWanted] = useState(true);
  const [generation, setGeneration] = useState(0);
  const [status, setStatus] = useState<Status>({ state: "idle", detail: {} });
  const [error, setError] = useState<AppError | null>(null);
  const [linkError, setLinkError] = useState<AppError | null>(null);
  const [title, setTitle] = useState("");
  const running = isRunning(sandbox);
  // waits tells that the sandbox runs soon with no action of the user.
  const waits = String(sandbox.state) === "creating" || String(sandbox.state) === "starting";
  const sandboxID = sandbox.id;

  useEffect(() => {
    linkRef.current = (text: string) => {
      const url = httpsLink(text);
      if (!url) {
        setLinkError({ code: Codes.invalid, message: "The app opens only https links from a terminal.", hint: "" });
        return;
      }
      setLinkError(null);
      void attempt(AppService.OpenURL(url)).then((r) => {
        if (r.error) {
          setLinkError(r.error);
        }
      });
    };
  });

  // The terminal: one for the life of the tab.
  useEffect(() => {
    const el = box.current;
    if (!el) {
      return;
    }
    const term = new Terminal({
      scrollback: Scrollback,
      cursorBlink: true,
      fontFamily: '"DejaVu Sans Mono", "Cascadia Mono", Menlo, ui-monospace, monospace',
      fontSize: 13,
      theme,
      linkHandler: { activate: (_ev, text) => linkRef.current(text), allowNonHttpProtocols: false },
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(el);
    termRef.current = term;
    const subs = [
      term.onData((d) => sessRef.current?.write(d)),
      term.onBinary((d) => sessRef.current?.write(binaryToBytes(d))),
      term.onResize(({ cols, rows }) => sessRef.current?.resize(cols, rows)),
      term.onTitleChange((t) => setTitle(cleanTitle(t))),
    ];
    let frame = 0;
    const fitNow = () => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(() => {
        try {
          fit.fit();
        } catch {
          // A hidden terminal has no size.
        }
      });
    };
    fitNow();
    const ro = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(fitNow);
    ro?.observe(el);
    return () => {
      ro?.disconnect();
      cancelAnimationFrame(frame);
      for (const s of subs) {
        s.dispose();
      }
      termRef.current = null;
      term.dispose();
    };
  }, []);

  // The session: a new one for each sandbox, kind and connect.
  useEffect(() => {
    const term = termRef.current;
    if (!running || !wanted || !term) {
      return;
    }
    let live = true;
    let execID = "";
    setError(null);
    setTitle("");
    setStatus({ state: "connecting", detail: {} });
    term.reset();
    TerminalService.Open(sandboxID, kind, term.cols, term.rows).then(
      (info) => {
        const id = typeof info?.exec_id === "string" ? info.exec_id : "";
        if (!live) {
          if (id) {
            void attempt(TerminalService.Close(id));
          }
          return;
        }
        if (!id || info?.stream !== StreamName) {
          setStatus({ state: "failed", detail: { message: "The app did not open a terminal session." } });
          return;
        }
        execID = id;
        const s = new AttachSession({
          execID: id,
          cols: term.cols,
          rows: term.rows,
          onOutput: (d) => {
            if (termRef.current === term) {
              term.write(d);
            }
          },
          onState: (st, detail) => {
            if (live) {
              setStatus({ state: st, detail });
            }
          },
        });
        sessRef.current = s;
        s.start();
        term.focus();
      },
      (err: unknown) => {
        if (live) {
          setError(toAppError(err));
          setStatus({ state: "failed", detail: {} });
        }
      },
    );
    return () => {
      live = false;
      const s = sessRef.current;
      sessRef.current = null;
      s?.close();
      if (execID) {
        void attempt(TerminalService.Close(execID));
      }
    };
  }, [sandboxID, running, wanted, kind, generation]);

  const connected = status.state === "open";
  const ended = status.state === "exited" || status.state === "closed" || status.state === "failed";
  const connect = () => {
    setWanted(true);
    setGeneration((g) => g + 1);
  };
  const disconnect = () => {
    setWanted(false);
    setStatus({ state: "closed", detail: {} });
  };
  const failMessage = status.state === "failed" && status.detail.message ? status.detail.message : "";

  return (
    <div className="terminal-tab" data-testid="terminal-tab">
      <div className="tab-toolbar">
        <label className="row">
          <span className="label">Session</span>
          <select
            className="input"
            value={kind}
            onChange={(e) => setKind(e.target.value === "shell" ? "shell" : "agent")}
            disabled={!running}
            data-testid="terminal-kind"
          >
            {TerminalKinds.map((k) => (
              <option key={k.kind} value={k.kind}>
                {k.label}
              </option>
            ))}
          </select>
        </label>
        <Menu
          label="Send signal"
          ariaLabel="Send a signal to the command"
          disabled={!connected}
          items={signalItems.map((s) => ({ label: s.label, onSelect: () => sessRef.current?.signal(s.sig) }))}
        />
        {connected || status.state === "connecting" ? (
          <button type="button" className="btn small" onClick={disconnect} disabled={!running}>
            Disconnect
          </button>
        ) : (
          <button type="button" className="btn small" onClick={connect} disabled={!running}>
            {ended ? "Connect again" : "Connect"}
          </button>
        )}
        <span className="muted terminal-status" role="status" data-testid="terminal-status" data-state={running ? status.state : "stopped"}>
          {running ? statusText(status, kind) : waits ? "The terminal opens when the sandbox runs." : "The sandbox does not run."}
        </span>
        {title ? (
          <span className="muted terminal-title" data-testid="terminal-title">
            Title: <Untrusted value={title} max={120} />
          </span>
        ) : null}
      </div>
      {waits ? (
        <div className="note info" role="status" data-testid="terminal-waits">
          <p>
            Sandpit {String(sandbox.state) === "creating" ? "makes" : "starts"} the sandbox. The terminal opens when the sandbox runs.
          </p>
        </div>
      ) : !running ? (
        <div className="note info" data-testid="terminal-stopped">
          <p>Start the sandbox to open a terminal.</p>
          <button type="button" className="btn small primary" onClick={onStart} disabled={busy}>
            Start
          </button>
        </div>
      ) : null}
      {error ? <ErrorNote error={error} title="Cannot open a terminal" /> : null}
      {failMessage ? <ErrorNote error={{ code: Codes.unavailable, message: failMessage, hint: "" }} title="The terminal stopped" /> : null}
      {linkError ? <ErrorNote error={linkError} title="Cannot open the link" onDismiss={() => setLinkError(null)} /> : null}
      <div className="terminal-box" ref={box} data-own-keys data-testid="terminal" aria-label="Terminal" />
    </div>
  );
}

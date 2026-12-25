// The Terminal tab: the agent session of the sandbox, and shells beside it.
// Each one has its own terminal (TerminalView.tsx). A shell keeps running
// when the user opens another screen: the tab lists the shells of this app
// run (TerminalService.Shells) and connects to them again.

import { type KeyboardEvent, useEffect, useRef, useState } from "react";
import { ConfirmDialog } from "../../components/ConfirmDialog.tsx";
import { Icon } from "../../components/Icon.tsx";
import { Menu } from "../../components/Menu.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { continues, continueTaken } from "../../lib/continue.ts";
import { type api, TerminalService } from "../../lib/services.ts";
import { keyText, leaveKeys, onMac } from "../../lib/shortcuts.ts";
import { FontSizes, keepFontSize, type Signal, storedFontSize } from "../../lib/terminal.ts";
import { hasConversations, isRunning } from "./model.ts";
import { type Kind, type Status, type TerminalActions, TerminalView } from "./TerminalView.tsx";

export interface TerminalTabProps {
  sandbox: api.Sandbox;
  /** busy tells that a start or stop of the sandbox has not ended. */
  busy: boolean;
  /** onStart starts the sandbox. */
  onStart: () => void;
  /** onStartToContinue starts the sandbox with no agent session. It tells if the sandbox runs. */
  onStartToContinue: () => PromiseLike<boolean>;
}

/** MaxShells is the most shells of a sandbox. The app has a limit for all terminals (bridge.MaxStreams). */
export const MaxShells = 8;

const signalItems: ReadonlyArray<{ sig: Signal; label: string }> = [
  { sig: "SIGINT", label: "Interrupt (SIGINT)" },
  { sig: "SIGTERM", label: "Terminate (SIGTERM)" },
  { sig: "SIGHUP", label: "Hang up (SIGHUP)" },
];

/** Session is a terminal of the tab. */
interface Session {
  id: number;
  kind: Kind;
  /** execID is "" until the app opened the session. */
  execID: string;
  /** number is the number of a shell, or 0. */
  number: number;
}

const agent: Session = { id: 0, kind: "agent", execID: "", number: 0 };
const idle: Status = { state: "idle", detail: {} };

function labelOf(s: Session): string {
  return s.kind === "agent" ? "Agent session" : s.number > 0 ? `Shell ${s.number}` : "New shell";
}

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
      return kind === "shell" ? "The terminal is not connected. The shell can still run in the sandbox." : "The terminal is not connected.";
  }
}

export function TerminalTab({ sandbox, busy, onStart, onStartToContinue }: TerminalTabProps) {
  const [sessions, setSessions] = useState<Session[]>([agent]);
  const [activeID, setActiveID] = useState(agent.id);
  const [statuses, setStatuses] = useState<Record<number, Status>>({});
  const [titles, setTitles] = useState<Record<number, string>>({});
  const [fontSize, setFontSize] = useState(storedFontSize);
  const [ending, setEnding] = useState<Session | null>(null);
  const views = useRef(new Map<number, TerminalActions>());
  const tabs = useRef<HTMLDivElement>(null);
  const nextID = useRef(1);
  const running = isRunning(sandbox);
  // goOn tells that the agent goes on with a conversation of the history.
  const [goOn] = useState(() => continues(sandbox.id));
  useEffect(() => continueTaken(sandbox.id), [sandbox.id]);
  // waits tells that the sandbox runs soon with no action of the user.
  const waits = String(sandbox.state) === "creating" || String(sandbox.state) === "starting";
  const sandboxID = sandbox.id;

  // The shells of the time before this tab. A stop of the sandbox ends all
  // of them.
  useEffect(() => {
    if (!running) {
      setSessions([agent]);
      setActiveID(agent.id);
      return;
    }
    let live = true;
    void attempt(TerminalService.Shells(sandboxID)).then((r) => {
      if (!live) {
        return;
      }
      setSessions((old) => {
        const known = new Set(old.map((s) => s.execID));
        const more = (r.value ?? [])
          .filter((x) => x.exec_id && !known.has(x.exec_id))
          .map((x): Session => ({ id: nextID.current++, kind: "shell", execID: x.exec_id, number: x.number ?? 0 }));
        return more.length > 0 ? [...old, ...more] : old;
      });
    });
    return () => {
      live = false;
    };
  }, [sandboxID, running]);

  const active = sessions.find((s) => s.id === activeID) ?? agent;
  const status = statuses[active.id] ?? idle;
  const title = titles[active.id] ?? "";
  const shells = sessions.filter((s) => s.kind === "shell").length;

  // The terminal gets the focus after it is on the screen.
  const focusNext = useRef(false);
  useEffect(() => {
    if (focusNext.current) {
      focusNext.current = false;
      views.current.get(activeID)?.focus();
    }
  }, [activeID]);
  const show = (id: number) => {
    if (id === activeID) {
      views.current.get(id)?.focus();
      return;
    }
    focusNext.current = true;
    setActiveID(id);
  };

  const newShell = () => {
    const s: Session = { id: nextID.current++, kind: "shell", execID: "", number: 0 };
    setSessions((old) => [...old, s]);
    show(s.id);
  };
  const remove = (s: Session) => {
    setEnding(null);
    const at = sessions.findIndex((x) => x.id === s.id);
    setSessions((old) => old.filter((x) => x.id !== s.id));
    if (activeID === s.id) {
      show((sessions[at + 1] ?? sessions[at - 1] ?? agent).id);
    }
    if (s.execID) {
      void attempt(TerminalService.End(s.execID));
    }
  };
  const end = (s: Session) => {
    if (s.kind !== "shell") {
      return;
    }
    // A terminal that lost its connection can have a shell that still runs.
    const st = statuses[s.id]?.state;
    if (st === "exited" || (s.execID === "" && st !== "connecting")) {
      remove(s);
    } else {
      setEnding(s);
    }
  };
  const onTabKey = (e: KeyboardEvent, s: Session) => {
    if (e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) {
      return;
    }
    const at = sessions.indexOf(s);
    const to = { ArrowRight: at + 1, ArrowLeft: at - 1, Home: 0, End: sessions.length - 1 }[e.key];
    if (to !== undefined) {
      e.preventDefault();
      const next = sessions[(to + sessions.length) % sessions.length];
      setActiveID(next.id);
      tabs.current?.querySelector<HTMLElement>(`[data-session="${next.id}"]`)?.focus();
    } else if (e.key === "Delete") {
      e.preventDefault();
      end(s);
    }
  };

  const zoom = (a: "larger" | "smaller" | "normal") =>
    setFontSize((n) => keepFontSize(a === "normal" ? FontSizes.normal : n + (a === "larger" ? 1 : -1)));
  const view = () => views.current.get(active.id);
  const startToContinue = async () => {
    const terminal = views.current.get(agent.id);
    terminal?.resumeNext(true);
    if (!(await onStartToContinue())) {
      terminal?.resumeNext(false);
    }
  };
  const connected = status.state === "open";
  const mac = onMac();
  const key = (k: string) => (mac ? `⌘${k}` : `Ctrl+${k}`);

  return (
    <div className="terminal-tab" data-testid="terminal-tab">
      <div className="terminal-bar">
        <div className="term-tabs" role="tablist" aria-label="Sandbox terminals" ref={tabs} data-testid="terminal-sessions">
          {sessions.map((s) => {
            const st = statuses[s.id]?.state;
            const mark = !running ? "" : st === "exited" ? " (ended)" : st === "failed" ? " (not connected)" : "";
            return (
              <button
                key={s.id}
                type="button"
                role="tab"
                id={`terminal-session-${s.id}`}
                className="term-tab"
                aria-selected={s.id === active.id}
                aria-controls={`terminal-panel-${s.id}`}
                aria-keyshortcuts={s.kind === "shell" ? "Delete" : undefined}
                tabIndex={s.id === active.id ? 0 : -1}
                data-session={s.id}
                data-testid={s.kind === "agent" ? "session-agent" : "session-shell"}
                onClick={() => show(s.id)}
                onKeyDown={(e) => onTabKey(e, s)}
                onAuxClick={(e) => {
                  if (e.button === 1) {
                    end(s);
                  }
                }}
              >
                {labelOf(s)}
                {mark ? <span className="muted">{mark}</span> : null}
                {s.kind === "shell" ? (
                  <span
                    className="term-close"
                    title="End the shell (Delete)"
                    data-testid="session-close"
                    onClick={(e) => {
                      e.stopPropagation();
                      end(s);
                    }}
                  >
                    <Icon name="close" />
                  </span>
                ) : null}
              </button>
            );
          })}
        </div>
        <button
          type="button"
          className="btn small"
          onClick={newShell}
          disabled={!running || shells >= MaxShells}
          title={shells >= MaxShells ? `A sandbox can have ${MaxShells} shells in the app. End one first.` : undefined}
          data-testid="terminal-new-shell"
        >
          New shell
        </button>
        <span className="grow" />
        <button type="button" className="btn small icon-btn" onClick={() => view()?.find()} disabled={!running} aria-label="Find in the terminal" title={`Find (${mac ? "⌘F" : "Ctrl+Shift+F"})`}>
          <Icon name="search" />
        </button>
        <button type="button" className="btn small icon-btn" onClick={() => zoom("smaller")} disabled={fontSize <= FontSizes.min} aria-label="Smaller text" title={`Smaller text (${key("-")})`}>
          <Icon name="smaller" />
        </button>
        <button type="button" className="btn small icon-btn" onClick={() => zoom("larger")} disabled={fontSize >= FontSizes.max} aria-label="Larger text" title={`Larger text (${key("+")})`}>
          <Icon name="larger" />
        </button>
        <Menu
          label="Send signal"
          ariaLabel="Send signal to the command"
          disabled={!connected}
          items={signalItems.map((s) => ({ label: s.label, onSelect: () => view()?.signal(s.sig) }))}
        />
        {connected || status.state === "connecting" ? (
          <button type="button" className="btn small" onClick={() => view()?.disconnect()} disabled={!running}>
            Disconnect
          </button>
        ) : (
          <button type="button" className="btn small" onClick={() => view()?.connect()} disabled={!running}>
            {status.state === "exited" && active.kind === "shell" ? "Start again" : "Connect again"}
          </button>
        )}
        {running && active.kind === "agent" && hasConversations(sandbox) && status.state === "exited" ? (
          <button type="button" className="btn small" onClick={() => view()?.connect(true)} data-testid="terminal-continue">
            Continue the last conversation
          </button>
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
          <div className="actions">
            <button type="button" className="btn small primary" onClick={onStart} disabled={busy}>
              Start
            </button>
            {hasConversations(sandbox) ? (
              <button type="button" className="btn small" onClick={() => void startToContinue()} disabled={busy} data-testid="terminal-start-continue">
                Start and continue the last conversation
              </button>
            ) : null}
          </div>
        </div>
      ) : null}
      {sessions.map((s) => (
        <div key={s.id} role="tabpanel" id={`terminal-panel-${s.id}`} aria-labelledby={`terminal-session-${s.id}`} className="terminal-panel" hidden={s.id !== active.id}>
          <TerminalView
            ref={(a: TerminalActions | null) => {
              if (a) {
                views.current.set(s.id, a);
              } else {
                views.current.delete(s.id);
              }
            }}
            sandboxID={sandboxID}
            kind={s.kind}
            execID={s.execID}
            running={running}
            shown={s.id === active.id}
            fontSize={fontSize}
            label={`Terminal, ${labelOf(s)}`}
            resumeFirst={goOn && s.kind === "agent"}
            onOpened={(execID, number) => setSessions((old) => old.map((x) => (x.id === s.id ? { ...x, execID, number } : x)))}
            onStatus={(st) => setStatuses((old) => ({ ...old, [s.id]: st }))}
            onTitle={(t) => setTitles((old) => ({ ...old, [s.id]: t }))}
            onFont={zoom}
            onLeave={() => tabs.current?.querySelector<HTMLElement>('[aria-selected="true"]')?.focus()}
          />
        </div>
      ))}
      <div className="terminal-foot">
        <span className="muted" role="status" data-testid="terminal-status" data-state={running ? status.state : "stopped"}>
          {running ? statusText(status, active.kind) : waits ? "The terminal opens when the sandbox runs." : "The sandbox does not run."}
        </span>
        {title ? (
          <span className="muted terminal-title" data-testid="terminal-title">
            Title: <Untrusted value={title} max={120} />
          </span>
        ) : null}
        <span className="grow" />
        <span className="muted">
          <kbd>{keyText(leaveKeys(mac), mac)}</kbd> leaves the terminal
        </span>
      </div>
      {ending ? (
        <ConfirmDialog title={`End ${labelOf(ending)}?`} confirmLabel="End the shell" danger onConfirm={() => remove(ending)} onCancel={() => setEnding(null)}>
          <p>The programs that run in the shell end too. A program that you started with nohup or setsid keeps running.</p>
        </ConfirmDialog>
      ) : null}
    </div>
  );
}

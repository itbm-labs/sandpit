// The Display tab: the screen of the virtual display of a sandbox. The RFB
// (VNC) client of noVNC draws the screen on a canvas, and sends the
// keyboard and the mouse of the user to the sandbox. noVNC talks to the
// VNC server through DisplayChannel and the display stream of the app
// (see lib/display.ts): the page opens no socket.
//
// The screen comes from the guest. noVNC draws it as pixels, never as
// HTML. The desktop name and the error texts show as escaped text. The tab
// never shares the clipboard: noVNC gets no clipboard text, and the tab
// ignores the clipboard events of noVNC. "Copy text to the sandbox" types
// a text with key events, when the user asks for it.

import RFB from "@novnc/novnc";
import { useCallback, useEffect, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { type AppError, Codes, toAppError } from "../../lib/errors.ts";
import { DisplayChannel, keysymsFor, MaxTypeText, sizeText, StreamName, textLength } from "../../lib/display.ts";
import { usePoll } from "../../lib/poll.ts";
import { type api, DisplayService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { isRunning, PollInterval } from "./model.ts";

export interface DisplayTabProps {
  sandbox: api.Sandbox;
  /** busy tells that a start or stop of the sandbox has not ended. */
  busy: boolean;
  /** onStart starts the sandbox. */
  onStart: () => void;
}

/** ConnState is the state of the connection to the display. */
export type ConnState = "idle" | "connecting" | "connected" | "closed" | "failed";

interface Conn {
  state: ConnState;
  /** message is the error text of a failed connection. */
  message?: string;
}

/** MaxDesktopName is the most characters of the desktop name that the tab shows. */
export const MaxDesktopName = 120;

function connText(c: Conn): string {
  switch (c.state) {
    case "idle":
    case "connecting":
      return "Connecting…";
    case "connected":
      return "Connected to the display.";
    case "closed":
      return "The display is not connected.";
    case "failed":
      return "The display is not connected.";
  }
}

export function DisplayTab({ sandbox, busy, onStart }: DisplayTabProps) {
  const screenRef = useRef<HTMLDivElement>(null);
  const rfbRef = useRef<RFB | null>(null);
  const [status, setStatus] = useState<api.SandboxDisplay | null>(null);
  const [statusError, setStatusError] = useState<AppError | null>(null);
  const [wanted, setWanted] = useState(true);
  const [generation, setGeneration] = useState(0);
  const [conn, setConn] = useState<Conn>({ state: "idle" });
  const [openError, setOpenError] = useState<AppError | null>(null);
  const [scale, setScale] = useState(true);
  const [name, setName] = useState("");
  const [text, setText] = useState("");
  const [typed, setTyped] = useState("");
  const running = isRunning(sandbox);
  const sandboxID = sandbox.id;
  const ready = running && status?.state === ("ready" as api.SandboxDisplayState);

  const load = useCallback(
    async (signal: AbortSignal) => {
      try {
        const st = await DisplayService.Status(sandboxID).cancelOn(signal);
        if (!signal.aborted) {
          setStatus(st);
          setStatusError(null);
        }
      } catch (err) {
        if (!signal.aborted) {
          setStatusError(toAppError(err));
        }
      }
    },
    [sandboxID],
  );
  const refresh = usePoll(load, PollInterval, running);
  useEffect(() => {
    if (!running) {
      setStatus(null);
    }
  }, [running]);
  // The connection reads the last values through refs, so that a change
  // of them does not make a new connection.
  const scaleRef = useRef(scale);
  const refreshRef = useRef(refresh);
  useEffect(() => {
    scaleRef.current = scale;
    refreshRef.current = refresh;
  });

  // The connection: a new one for each sandbox and each connect.
  useEffect(() => {
    const el = screenRef.current;
    if (!ready || !wanted || !el) {
      return;
    }
    let live = true;
    let sessionID = "";
    let channel: DisplayChannel | null = null;
    setOpenError(null);
    setName("");
    setTyped("");
    setConn({ state: "connecting" });
    const p = DisplayService.Open(sandboxID);
    p.then(
      (info) => {
        const id = typeof info?.session_id === "string" ? info.session_id : "";
        if (!live) {
          if (id) {
            void attempt(DisplayService.Close(id));
          }
          return;
        }
        if (!id || info?.stream !== StreamName) {
          setConn({ state: "failed", message: "The app did not open a display session." });
          return;
        }
        sessionID = id;
        const ch = new DisplayChannel({ sessionID: id });
        channel = ch;
        let rfb: RFB;
        try {
          rfb = new RFB(el, ch, { shared: true });
        } catch {
          setConn({ state: "failed", message: "The app could not start the display client." });
          return;
        }
        rfbRef.current = rfb;
        rfb.scaleViewport = scaleRef.current;
        rfb.resizeSession = false;
        rfb.clipViewport = false;
        rfb.focusOnClick = true;
        rfb.background = "#11151c";
        // clientFailure is the reason of the client when it ends the
        // connection itself. noVNC sends the disconnect event after it, so
        // the disconnect handler must keep this text.
        let clientFailure = "";
        const failClient = (message: string, disconnect: boolean) => {
          clientFailure = message;
          setConn({ state: "failed", message });
          if (disconnect) {
            rfb.disconnect();
          }
        };
        rfb.addEventListener("connect", () => {
          if (live) {
            setConn({ state: "connected" });
            rfb.focus({ preventScroll: true });
          }
        });
        rfb.addEventListener("disconnect", (ev) => {
          if (!live) {
            return;
          }
          if (rfbRef.current === rfb) {
            rfbRef.current = null;
          }
          const clean = (ev as CustomEvent<{ clean?: boolean }>).detail?.clean === true;
          const failure = ch.failure || clientFailure;
          if (failure) {
            setConn({ state: "failed", message: failure });
          } else if (clean) {
            setConn({ state: "closed" });
          } else {
            setConn({ state: "failed", message: "The display connection ended." });
          }
          refreshRef.current();
        });
        rfb.addEventListener("desktopname", (ev) => {
          if (live) {
            setName(cleanText((ev as CustomEvent<{ name?: unknown }>).detail?.name, MaxDesktopName));
          }
        });
        rfb.addEventListener("credentialsrequired", () => {
          // The daemon gives the page a VNC server with no password.
          if (live) {
            failClient("The VNC server of the sandbox asks for a password. The app cannot give one.", true);
          }
        });
        rfb.addEventListener("serververification", () => {
          // The VNC server of the daemon uses no encryption. The app cannot
          // check the key of another server, so it does not continue.
          if (live) {
            failClient("The VNC server of the sandbox asks the app to check its key. The app cannot check it.", true);
          }
        });
        rfb.addEventListener("securityfailure", (ev) => {
          // noVNC ends the connection after this event.
          if (live) {
            const reason = cleanText((ev as CustomEvent<{ reason?: unknown }>).detail?.reason, Limits.message);
            failClient(reason ? `The VNC server refused the connection: ${reason}` : "The VNC server refused the connection.", false);
          }
        });
        ch.start();
      },
      (err: unknown) => {
        if (live) {
          setOpenError(toAppError(err));
          setConn({ state: "failed" });
          refreshRef.current();
        }
      },
    );
    return () => {
      live = false;
      const rfb = rfbRef.current;
      rfbRef.current = null;
      try {
        rfb?.disconnect();
      } catch {
        // The client is closed.
      }
      channel?.close();
      if (sessionID) {
        void attempt(DisplayService.Close(sessionID));
      }
      setConn((c) => (c.state === "connected" || c.state === "connecting" ? { state: "idle" } : c));
    };
  }, [sandboxID, ready, wanted, generation]);

  useEffect(() => {
    if (rfbRef.current) {
      rfbRef.current.scaleViewport = scale;
    }
  }, [scale]);

  const connected = conn.state === "connected";
  const connect = () => {
    setWanted(true);
    setGeneration((g) => g + 1);
  };
  const disconnect = () => {
    setWanted(false);
    setConn({ state: "closed" });
  };
  const ctrlAltDel = () => {
    rfbRef.current?.sendCtrlAltDel();
    rfbRef.current?.focus({ preventScroll: true });
  };

  const length = textLength(text);
  const tooLong = length > MaxTypeText;
  const typeText = () => {
    const rfb = rfbRef.current;
    if (!rfb || !connected || text === "" || tooLong) {
      return;
    }
    const t = keysymsFor(text);
    for (const k of t.keysyms) {
      rfb.sendKey(k, null);
    }
    const n = t.keysyms.length;
    let msg = `Typed ${n} ${n === 1 ? "character" : "characters"} into the sandbox.`;
    if (t.skipped > 0) {
      msg += ` Left out ${t.skipped} control ${t.skipped === 1 ? "character" : "characters"}.`;
    }
    setTyped(msg);
    rfb.focus({ preventScroll: true });
  };

  const enabled = status?.enabled !== false;
  const state = status?.state;
  const size = sizeText(status?.width ?? sandbox.display?.width, status?.height ?? sandbox.display?.height);
  // A display that failed has no screen to show.
  const showScreen = running && enabled && state !== ("failed" as api.SandboxDisplayState);
  const failMessage = conn.state === "failed" && conn.message ? conn.message : "";

  return (
    <div className="display-tab" data-testid="display-tab">
      <div className="tab-toolbar">
        {connected || conn.state === "connecting" ? (
          <button type="button" className="btn small" onClick={disconnect} disabled={!ready} data-testid="display-disconnect">
            Disconnect
          </button>
        ) : (
          <button type="button" className="btn small" onClick={connect} disabled={!ready} data-testid="display-connect">
            {conn.state === "closed" || conn.state === "failed" ? "Connect again" : "Connect"}
          </button>
        )}
        <label className="row">
          <input type="checkbox" checked={scale} onChange={(e) => setScale(e.target.checked)} data-testid="display-scale" />
          Scale to fit
        </label>
        <button type="button" className="btn small" onClick={ctrlAltDel} disabled={!connected} data-testid="display-cad">
          Send Ctrl+Alt+Del
        </button>
        <span className="muted display-status" role="status" data-testid="display-status" data-state={ready ? conn.state : (state ?? "stopped")}>
          {!running
            ? "The sandbox does not run."
            : !ready
              ? state === ("starting" as api.SandboxDisplayState)
                ? "The display starts…"
                : state === ("failed" as api.SandboxDisplayState)
                  ? "The display does not work."
                  : "Loading the display…"
              : connText(conn)}
        </span>
        {size ? (
          <span className="muted display-size" data-testid="display-size">
            {size}
          </span>
        ) : null}
        {name ? (
          <span className="muted display-name" data-testid="display-name">
            Desktop: <Untrusted value={name} max={MaxDesktopName} />
          </span>
        ) : null}
      </div>
      {!running ? (
        <div className="note info" data-testid="display-stopped">
          <p>Start the sandbox to see its display.</p>
          <button type="button" className="btn small primary" onClick={onStart} disabled={busy}>
            Start
          </button>
        </div>
      ) : null}
      {running && status && !status.enabled ? (
        <div className="note info" data-testid="display-off">
          <p>This sandbox has no display. The display is fixed when you make a sandbox.</p>
        </div>
      ) : null}
      {running && state === ("failed" as api.SandboxDisplayState) ? (
        <div className="note warn" role="alert" data-testid="display-failed">
          <div>
            <p>
              The display of the sandbox does not work. <Untrusted value={status?.error} max={Limits.message} />
            </p>
            <p className="hint">The template needs a VNC X server, for example TigerVNC Xvnc. The sandbox tries again to start the display.</p>
          </div>
        </div>
      ) : null}
      {statusError && running ? <ErrorNote error={statusError} title="Cannot load the display" /> : null}
      {openError ? <ErrorNote error={openError} title="Cannot connect to the display" /> : null}
      {failMessage ? <ErrorNote error={{ code: Codes.unavailable, message: failMessage, hint: "" }} title="The display stopped" /> : null}
      <div
        className="display-screen"
        ref={screenRef}
        hidden={!showScreen}
        data-own-keys
        data-testid="display-screen"
        data-scale={scale ? "fit" : "full"}
        role="group"
        aria-label="Screen of the sandbox"
      />
      <section className="display-type" aria-labelledby="display-type-title">
        <h2 id="display-type-title">Copy text to the sandbox</h2>
        <p className="help">
          The app types the text into the window that has the keyboard focus in the sandbox. It does not use the clipboard. It types at most{" "}
          {MaxTypeText} characters at a time.
        </p>
        <textarea
          className="input mono"
          rows={3}
          value={text}
          onChange={(e) => {
            setText(e.target.value);
            setTyped("");
          }}
          spellCheck={false}
          autoComplete="off"
          aria-label="Text to type into the sandbox"
          data-testid="display-text"
        />
        <div className="row">
          <button type="button" className="btn small" onClick={typeText} disabled={!connected || text === "" || tooLong} data-testid="display-type">
            Type into the sandbox
          </button>
          {tooLong ? (
            <span className="muted" data-testid="display-text-long">
              The text has {length} characters. Remove {length - MaxTypeText}.
            </span>
          ) : null}
          {typed ? (
            <span className="muted" role="status" data-testid="display-typed">
              {typed}
            </span>
          ) : null}
        </div>
      </section>
    </div>
  );
}

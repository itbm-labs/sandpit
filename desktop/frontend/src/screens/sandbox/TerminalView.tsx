// <TerminalView> is one terminal of the Terminal tab: an xterm.js terminal
// on the attach stream of a command session (see lib/terminal.ts).
//
// The output comes from the guest. xterm.js shows it as text in its own
// elements, never as HTML. The terminal has no clipboard addon (so a
// command cannot read or set the clipboard with OSC 52) and no web links
// addon (so plain text never becomes a link). A command can still make an
// OSC 8 link: the link handler opens only an https link, and only through
// AppService.OpenURL, which asks the user in a native dialog first.
//
// The page cannot read the clipboard. The keys of the browser for a paste
// work, because the user presses them. The entry Paste of the menu asks the
// Go side (TerminalService.Paste), which shows the text in a native dialog
// first.

import { FitAddon } from "@xterm/addon-fit";
import { SearchAddon } from "@xterm/addon-search";
import { Terminal } from "@xterm/xterm";
import "@xterm/xterm/css/xterm.css";
import { type Ref, useEffect, useImperativeHandle, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Icon } from "../../components/Icon.tsx";
import { ContextMenu, type MenuItem } from "../../components/Menu.tsx";
import { attempt } from "../../lib/call.ts";
import { copyText } from "../../lib/copy.ts";
import { type AppError, Codes, toAppError } from "../../lib/errors.ts";
import { AppService, TerminalService } from "../../lib/services.ts";
import { onMac } from "../../lib/shortcuts.ts";
import {
  AttachSession,
  binaryToBytes,
  cleanPaste,
  cleanTitle,
  httpsLink,
  Scrollback,
  type SessionState,
  type Signal,
  type StateDetail,
  StreamName,
  type TerminalAction,
  terminalAction,
} from "../../lib/terminal.ts";

export type Kind = "agent" | "shell";

/** Status is the state of the session of a terminal. */
export interface Status {
  state: SessionState;
  detail: StateDetail;
}

/** TerminalActions are the actions of the buttons over the terminal. */
export interface TerminalActions {
  items: () => MenuItem[];
  find: () => void;
  signal: (s: Signal) => void;
  /** connect opens a new session. With resume, the agent goes on with its last conversation. */
  connect: (resume?: boolean) => void;
  /** resumeNext tells if the agent goes on with its last conversation when the sandbox runs. */
  resumeNext: (on: boolean) => void;
  disconnect: () => void;
  focus: () => void;
}

export interface TerminalViewProps {
  sandboxID: string;
  kind: Kind;
  /** execID is the session of a shell that runs, or "" for a new session. */
  execID: string;
  /** running tells that the sandbox runs. */
  running: boolean;
  /** shown tells that this terminal is on the screen. */
  shown: boolean;
  fontSize: number;
  label: string;
  /** resumeFirst makes the first agent session go on with the last conversation. */
  resumeFirst?: boolean;
  ref: Ref<TerminalActions>;
  onOpened: (execID: string, number: number) => void;
  onStatus: (s: Status) => void;
  onTitle: (title: string) => void;
  onFont: (a: "larger" | "smaller" | "normal") => void;
  /** onLeave moves the focus out of the terminal. */
  onLeave: () => void;
}

// The terminal has its own dark colours in both themes, as most terminals
// do.
const theme = {
  background: "#11151c",
  foreground: "#e5e8ee",
  cursor: "#e5e8ee",
  selectionBackground: "#3a4a66",
};

const matches = {
  matchBackground: "#5c4a12",
  matchOverviewRuler: "#d9a520",
  activeMatchBackground: "#a8670a",
  activeMatchColorOverviewRuler: "#ffc24d",
};

export function TerminalView({ sandboxID, kind, execID, running, shown, fontSize, label, resumeFirst = false, ref, onOpened, onStatus, onTitle, onFont, onLeave }: TerminalViewProps) {
  const box = useRef<HTMLDivElement>(null);
  const termRef = useRef<Terminal | null>(null);
  const fitRef = useRef<() => void>(() => undefined);
  const searchRef = useRef<SearchAddon | null>(null);
  const sessRef = useRef<AttachSession | null>(null);
  // exec is the session of this terminal. It stays after a disconnect, so
  // that a shell connects to the same session again.
  const exec = useRef(execID);
  // ended is the session of a shell that ended. The app forgets it before it
  // opens the next one, so that the shell keeps its number.
  const ended = useRef("");
  // afterFail tells that the last connection failed. The command can still
  // run, so the view asks for the shells before it connects again.
  const afterFail = useRef(false);
  // resume tells that the next agent session goes on with the last
  // conversation of the agent.
  const resume = useRef(resumeFirst);
  const [wanted, setWanted] = useState(true);
  const [generation, setGeneration] = useState(0);
  const [status, setStatus] = useState<Status>({ state: "idle", detail: {} });
  const [error, setError] = useState<AppError | null>(null);
  const [note, setNote] = useState<{ title: string; error: AppError } | null>(null);
  // told tells what came of the last conversation.
  const [told, setTold] = useState("");
  const [finding, setFinding] = useState(false);
  const [menu, setMenu] = useState<{ x: number; y: number; from: Element } | null>(null);
  const [pasting, setPasting] = useState(false);

  const focus = () => termRef.current?.focus();
  const copy = () => {
    const text = termRef.current?.getSelection() ?? "";
    if (text !== "" && !copyText(text)) {
      setNote({ title: "Cannot copy the text", error: { code: Codes.internal, message: "The app cannot write to the clipboard.", hint: "" } });
    }
  };
  const paste = async () => {
    if (pasting || exec.current === "") {
      return;
    }
    setPasting(true);
    const r = await attempt(TerminalService.Paste(exec.current));
    setPasting(false);
    if (r.error) {
      setNote({ title: "Cannot paste the text", error: r.error });
      return;
    }
    const text = cleanPaste(r.value ?? "");
    if (text !== "") {
      termRef.current?.paste(text);
    }
    focus();
  };
  const items = (): MenuItem[] => {
    const mac = onMac();
    const keys = (other: string, onMacOS: string) => (mac ? onMacOS : other);
    return [
      { label: "Copy", onSelect: copy, disabled: !termRef.current?.hasSelection(), keys: keys("Ctrl+Shift+C", "Meta+C") },
      { label: "Paste…", onSelect: () => void paste(), disabled: status.state !== "open" || pasting, keys: keys("Ctrl+Shift+V", "Meta+V") },
      { label: "Select all", onSelect: () => termRef.current?.selectAll() },
      { label: "Clear", onSelect: () => termRef.current?.clear(), title: "Remove the output of the terminal. The command keeps running." },
      { label: "Find…", onSelect: () => setFinding(true), keys: keys("Ctrl+Shift+F", "Meta+F") },
    ];
  };
  const connect = (goOn = false) => {
    resume.current = goOn;
    if (kind === "shell" && status.state === "exited") {
      ended.current = exec.current;
      exec.current = "";
    }
    afterFail.current = status.state === "failed";
    setWanted(true);
    setGeneration((g) => g + 1);
  };
  const resumeNext = (on: boolean) => {
    resume.current = on;
    if (on) {
      setWanted(true);
    }
  };
  const disconnect = () => {
    setWanted(false);
    setStatus({ state: "closed", detail: {} });
  };
  useImperativeHandle(ref, () => ({ items, find: () => setFinding(true), signal: (s) => sessRef.current?.signal(s), connect, resumeNext, disconnect, focus }));

  // The callbacks of the terminal and of the session always use the last
  // functions of the tab.
  const act = (a: TerminalAction) => {
    switch (a) {
      case "copy":
        copy();
        return;
      case "find":
        setFinding(true);
        return;
      case "leave":
        onLeave();
        return;
      default:
        onFont(a);
    }
  };
  const openLink = (text: string) => {
    const title = "Cannot open the link";
    const url = httpsLink(text);
    if (!url) {
      setNote({ title, error: { code: Codes.invalid, message: "The app opens only https links from a terminal.", hint: "" } });
      return;
    }
    setNote(null);
    void attempt(AppService.OpenURL(url)).then((r) => {
      if (r.error) {
        setNote({ title, error: r.error });
      }
    });
  };
  const now = useRef({ act, openLink, onOpened, onStatus, onTitle });
  useEffect(() => {
    now.current = { act, openLink, onOpened, onStatus, onTitle };
  });
  useEffect(() => {
    now.current.onStatus(status);
  }, [status]);

  // The terminal: one for the life of the view.
  useEffect(() => {
    const el = box.current;
    if (!el) {
      return;
    }
    const term = new Terminal({
      // The marks of the search need this.
      allowProposedApi: true,
      scrollback: Scrollback,
      cursorBlink: true,
      fontFamily: '"DejaVu Sans Mono", "Cascadia Mono", Menlo, ui-monospace, monospace',
      fontSize,
      theme,
      linkHandler: { activate: (_ev, text) => now.current.openLink(text), allowNonHttpProtocols: false },
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    const search = new SearchAddon();
    term.loadAddon(search);
    searchRef.current = search;
    term.attachCustomKeyEventHandler((e) => {
      const a = terminalAction(e, onMac());
      if (!a) {
        return true;
      }
      if (e.type === "keydown") {
        e.preventDefault();
        now.current.act(a);
      }
      return false;
    });
    term.open(el);
    termRef.current = term;
    const subs = [
      term.onData((d) => sessRef.current?.write(d)),
      term.onBinary((d) => sessRef.current?.write(binaryToBytes(d))),
      term.onResize(({ cols, rows }) => sessRef.current?.resize(cols, rows)),
      term.onTitleChange((t) => now.current.onTitle(cleanTitle(t))),
    ];
    // xterm.js sends a paste as it is. The app cleans it first.
    const onPaste = (e: ClipboardEvent) => {
      e.preventDefault();
      e.stopPropagation();
      const text = cleanPaste(e.clipboardData?.getData("text/plain") ?? "");
      if (text !== "") {
        term.paste(text);
      }
    };
    const onMenu = (e: MouseEvent) => {
      e.preventDefault();
      e.stopPropagation();
      const r = el.getBoundingClientRect();
      // The menu key of the keyboard gives no place of the mouse.
      const key = e.clientX <= 0 && e.clientY <= 0;
      setMenu({ x: key ? r.left + 16 : e.clientX, y: key ? r.top + 16 : e.clientY, from: el });
    };
    el.addEventListener("paste", onPaste, true);
    el.addEventListener("contextmenu", onMenu, true);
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
    fitRef.current = fitNow;
    fitNow();
    const ro = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(fitNow);
    ro?.observe(el);
    return () => {
      ro?.disconnect();
      cancelAnimationFrame(frame);
      el.removeEventListener("paste", onPaste, true);
      el.removeEventListener("contextmenu", onMenu, true);
      for (const s of subs) {
        s.dispose();
      }
      termRef.current = null;
      searchRef.current = null;
      fitRef.current = () => undefined;
      term.dispose();
    };
    // The next effect changes the size of the text.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useEffect(() => {
    if (termRef.current) {
      termRef.current.options.fontSize = fontSize;
      fitRef.current();
    }
  }, [fontSize]);

  const shownNow = useRef(shown);
  useEffect(() => {
    shownNow.current = shown;
  }, [shown]);

  // After a stop, the next session is a usual one again.
  useEffect(
    () =>
      running
        ? () => {
            resume.current = false;
          }
        : undefined,
    [running],
  );

  // The session: a new one for each connect. A shell that runs keeps its
  // session: the app shows the output of the time between.
  useEffect(() => {
    const term = termRef.current;
    if (!running || !wanted || !term) {
      return;
    }
    let live = true;
    setError(null);
    setTold("");
    now.current.onTitle("");
    setStatus({ state: "connecting", detail: {} });
    const fail = (e: AppError) => {
      setError(e);
      setStatus({ state: "failed", detail: {} });
    };
    const attach = (id: string) => {
      // The daemon sends the last output of the session again.
      term.reset();
      const s = new AttachSession({
        execID: id,
        cols: term.cols,
        rows: term.rows,
        onOutput: (d) => {
          if (termRef.current === term) {
            term.write(d);
          }
        },
        onState: (state, detail) => {
          if (live) {
            setStatus({ state, detail });
          }
        },
      });
      sessRef.current = s;
      s.start();
      if (shownNow.current) {
        term.focus();
      }
    };
    const old = exec.current;
    if (kind === "shell" && old !== "" && afterFail.current) {
      void attempt(TerminalService.Shells(sandboxID)).then((r) => {
        if (!live) {
          return;
        }
        if (r.error) {
          fail(r.error);
        } else if ((r.value ?? []).some((x) => x.exec_id === old)) {
          attach(old);
        } else {
          // The daemon does not have the shell any more. The user decides
          // if a new one starts.
          setStatus({ state: "exited", detail: {} });
        }
      });
    } else if (kind === "shell" && old !== "") {
      attach(old);
    } else {
      const goOn = kind === "agent" && resume.current;
      const open = async () => {
        if (ended.current !== "") {
          await attempt(TerminalService.Close(ended.current));
          ended.current = "";
        }
        return goOn ? TerminalService.Continue(sandboxID, term.cols, term.rows) : TerminalService.Open(sandboxID, kind, term.cols, term.rows);
      };
      open().then(
        (info) => {
          const id = typeof info?.exec_id === "string" ? info.exec_id : "";
          if (!live) {
            if (id) {
              void attempt(kind === "shell" ? TerminalService.End(id) : TerminalService.Close(id));
            }
            return;
          }
          if (!id || info?.stream !== StreamName) {
            setStatus({ state: "failed", detail: { message: "The app did not open a terminal session." } });
            return;
          }
          exec.current = id;
          if (goOn && !info.started) {
            setTold("The agent runs already, so it goes on with its current conversation.");
          } else if (goOn && !info.resumed) {
            setTold("The agent has no earlier conversation that it can open in a terminal, so it started a new one.");
          }
          now.current.onOpened(id, info.number ?? 0);
          attach(id);
        },
        (err: unknown) => {
          if (live) {
            fail(toAppError(err));
          }
        },
      );
    }
    return () => {
      live = false;
      const s = sessRef.current;
      sessRef.current = null;
      s?.close();
      if (kind === "agent" && exec.current !== "") {
        void attempt(TerminalService.Close(exec.current));
        exec.current = "";
      }
    };
  }, [sandboxID, running, wanted, kind, generation]);

  const failMessage = status.state === "failed" && status.detail.message ? status.detail.message : "";
  return (
    <div className="terminal-view">
      {error ? <ErrorNote error={error} title="Cannot open a terminal" /> : null}
      {failMessage ? <ErrorNote error={{ code: Codes.unavailable, message: failMessage, hint: "" }} title="The terminal stopped" /> : null}
      {note ? <ErrorNote error={note.error} title={note.title} onDismiss={() => setNote(null)} /> : null}
      {running && told ? (
        <p className="muted" role="status" data-testid="terminal-note">
          {told}
        </p>
      ) : null}
      <div className="terminal-frame">
        {finding ? (
          <FindBar
            search={searchRef}
            onClose={() => {
              setFinding(false);
              focus();
            }}
          />
        ) : null}
        <div className="terminal-box" ref={box} data-own-keys data-testid="terminal" role="group" aria-label={label} />
      </div>
      {menu ? (
        <ContextMenu label="Terminal actions" items={items()} x={menu.x} y={menu.y} from={menu.from} onClose={() => setMenu(null)} onFocusBack={focus} />
      ) : null}
    </div>
  );
}

/** FindBar searches in the output of a terminal, from the last line up. */
function FindBar({ search, onClose }: { search: { current: SearchAddon | null }; onClose: () => void }) {
  const [text, setText] = useState("");
  const [count, setCount] = useState<{ index: number; count: number } | null>(null);
  const field = useRef<HTMLInputElement>(null);
  useEffect(() => {
    field.current?.focus();
    const addon = search.current;
    const sub = addon?.onDidChangeResults((r) => setCount({ index: r.resultIndex, count: r.resultCount }));
    return () => {
      sub?.dispose();
      addon?.clearDecorations();
    };
  }, [search]);
  const find = (value: string, up: boolean) => {
    const opts = { decorations: matches, incremental: up };
    if (value === "") {
      search.current?.clearDecorations();
      setCount(null);
    } else if (up) {
      search.current?.findPrevious(value, opts);
    } else {
      search.current?.findNext(value, opts);
    }
  };
  const found = !count || text === "" ? "" : count.count === 0 ? "No matches" : count.index < 0 ? `${count.count}+ matches` : `${count.index + 1} of ${count.count}`;
  return (
    <div className="find-bar" role="search" data-testid="terminal-find">
      <input
        ref={field}
        type="text"
        className="input"
        aria-label="Find in the terminal"
        placeholder="Find"
        value={text}
        maxLength={200}
        spellCheck={false}
        onChange={(e) => {
          setText(e.target.value);
          find(e.target.value, true);
        }}
        onKeyDown={(e) => {
          if (e.key === "Enter") {
            e.preventDefault();
            find(text, !e.shiftKey);
          } else if (e.key === "Escape") {
            e.preventDefault();
            e.stopPropagation();
            onClose();
          }
        }}
      />
      <span className="muted find-count" role="status">
        {found}
      </span>
      <button type="button" className="btn small icon-btn" onClick={() => find(text, true)} disabled={text === ""} aria-label="Previous match" title="Previous match (Enter)">
        <Icon name="up" />
      </button>
      <button type="button" className="btn small icon-btn" onClick={() => find(text, false)} disabled={text === ""} aria-label="Next match" title="Next match (Shift+Enter)">
        <Icon name="down" />
      </button>
      <button type="button" className="btn small icon-btn" onClick={onClose} aria-label="Close the search" title="Close the search (Esc)">
        <Icon name="close" />
      </button>
    </div>
  );
}

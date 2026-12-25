// The command palette (Ctrl+K, or Cmd+K on macOS): one field that finds a
// sandbox, a screen or an action. The field keeps the focus. The arrow keys
// select an entry, and Enter runs it.

import { type KeyboardEvent, useEffect, useId, useMemo, useRef, useState } from "react";
import { useCall } from "../lib/call.ts";
import { useDaemon } from "../lib/daemon.ts";
import { SandboxService } from "../lib/services.ts";
import { sortRows } from "../screens/sandboxes/model.ts";
import { type Command, commands, findCommands, runCommand } from "./commands.ts";
import { Modal } from "./Modal.tsx";
import { Untrusted } from "./Untrusted.tsx";

export interface PaletteProps {
  onClose: () => void;
  /** onHelp shows the list of the shortcuts. */
  onHelp: () => void;
}

/** Page is the number of entries that the Page Up and Page Down keys move. */
const Page = 8;

export function Palette({ onClose, onHelp }: PaletteProps) {
  const daemon = useDaemon();
  const list = useCall(() => (daemon.connected ? SandboxService.List() : Promise.resolve([])), [daemon.connected]);
  const [query, setQuery] = useState("");
  const [at, setAt] = useState(0);
  const id = useId();
  const active = useRef<HTMLLIElement>(null);
  const all = useMemo(
    () => commands({ rows: sortRows(list.data ?? []), connected: daemon.connected, onHelp }),
    [list.data, daemon.connected, onHelp],
  );
  const found = useMemo(() => findCommands(all, query), [all, query]);
  const index = Math.min(at, found.length - 1);

  useEffect(() => {
    active.current?.scrollIntoView?.({ block: "nearest" });
  }, [index, found]);

  const run = (c: Command | undefined) => {
    if (c) {
      onClose();
      runCommand(c);
    }
  };

  const onKey = (e: KeyboardEvent) => {
    const n = found.length;
    const go = (to: number) => {
      e.preventDefault();
      if (n > 0) {
        setAt(to);
      }
    };
    switch (e.key) {
      case "ArrowDown":
        go((index + 1) % n);
        return;
      case "ArrowUp":
        go((index - 1 + n) % n);
        return;
      case "PageDown":
        go(Math.min(index + Page, n - 1));
        return;
      case "PageUp":
        go(Math.max(index - Page, 0));
        return;
      case "Enter":
        // Enter also ends the text of an input method.
        if (!e.nativeEvent.isComposing) {
          e.preventDefault();
          run(found[index]);
        }
    }
  };

  return (
    <Modal title="Find a sandbox, a screen or an action" hideTitle onClose={onClose} beside="always" className="palette" testId="palette">
      <input
        type="text"
        className="input palette-input"
        role="combobox"
        aria-label="Find a sandbox, a screen or an action"
        aria-expanded="true"
        aria-controls={`${id}-list`}
        aria-activedescendant={index >= 0 ? `${id}-${index}` : undefined}
        aria-autocomplete="list"
        placeholder="Find a sandbox, a screen or an action"
        value={query}
        maxLength={200}
        autoComplete="off"
        spellCheck={false}
        onChange={(e) => {
          setQuery(e.target.value);
          setAt(0);
        }}
        onKeyDown={onKey}
        data-autofocus
      />
      {list.error ? (
        <p className="palette-note" role="status">
          Cannot list the sandboxes: <Untrusted value={list.error.message} max={200} />
        </p>
      ) : null}
      <ul className="palette-list" role="listbox" id={`${id}-list`} aria-label="Results">
        {found.map((c, i) => (
          <li
            key={c.id}
            id={`${id}-${i}`}
            ref={i === index ? active : undefined}
            role="option"
            aria-selected={i === index}
            className="palette-item"
            // The field keeps the focus.
            onMouseDown={(e) => e.preventDefault()}
            onMouseMove={() => setAt(i)}
            onClick={() => run(c)}
            data-testid="palette-item"
          >
            <span className="palette-label">
              {c.label}
              {c.name !== undefined ? (
                <>
                  {" "}
                  <strong>
                    <Untrusted value={c.name} max={64} />
                  </strong>
                </>
              ) : null}
            </span>
            {c.note ? (
              <span className="palette-about">
                <Untrusted value={c.note} max={80} />
              </span>
            ) : null}
          </li>
        ))}
      </ul>
      <p className="palette-note" role="status">
        {found.length === 0 ? (list.loading && daemon.connected ? "Loading the sandboxes…" : "Nothing found. Try another word.") : ""}
      </p>
    </Modal>
  );
}

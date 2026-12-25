// The keyboard shortcuts of the main window (lib/shortcuts.ts): the command
// palette, the list of the shortcuts, and the keys that go to a screen. The
// approval window has no shortcuts.

import { useCallback, useEffect, useRef } from "react";
import { useDaemon } from "../lib/daemon.ts";
import { navigate } from "../lib/router.ts";
import { keyText, leaveKeys, onMac, type ShortcutHelp, shortcutHelp, shortcutOf, terminalHelp } from "../lib/shortcuts.ts";
import { navRoutes } from "../routes.tsx";
import { newSandbox } from "./commands.ts";
import { Modal, modalOpen } from "./Modal.tsx";
import { Palette } from "./Palette.tsx";

/** Panel is the part of the shortcuts that shows. */
export type Panel = "palette" | "help" | null;

export interface ShortcutsProps {
  panel: Panel;
  onPanel: (p: Panel) => void;
}

export function Shortcuts({ panel, onPanel }: ShortcutsProps) {
  const daemon = useDaemon();
  const now = useRef({ panel, onPanel, connected: daemon.connected });
  useEffect(() => {
    now.current = { panel, onPanel, connected: daemon.connected };
  });

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const s = shortcutOf(e);
      if (!s) {
        return;
      }
      const { panel: shown, onPanel: show, connected } = now.current;
      if (modalOpen()) {
        // The same keys close the palette. Each other dialog keeps the keys.
        if (s.do === "palette" && shown === "palette") {
          e.preventDefault();
          show(null);
        }
        return;
      }
      if (s.do === "filter") {
        const filter = document.querySelector<HTMLInputElement>("[data-filter]");
        if (filter) {
          e.preventDefault();
          filter.focus();
          filter.select();
        }
        return;
      }
      e.preventDefault();
      switch (s.do) {
        case "palette":
        case "help":
          show(s.do);
          return;
        case "new":
          newSandbox(connected);
          return;
        case "settings":
          navigate("/settings");
          return;
        case "screen":
          navigate(navRoutes()[s.screen - 1].pattern);
      }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);

  const close = useCallback(() => onPanel(null), [onPanel]);
  const help = useCallback(() => onPanel("help"), [onPanel]);
  if (panel === "palette") {
    return <Palette onClose={close} onHelp={help} />;
  }
  return panel === "help" ? <HelpDialog onClose={close} /> : null;
}

function HelpDialog({ onClose }: { onClose: () => void }) {
  const mac = onMac();
  return (
    <Modal
      title="Keyboard shortcuts"
      onClose={onClose}
      testId="shortcuts"
      footer={
        <button type="button" className="btn" onClick={onClose} data-autofocus>
          Close
        </button>
      }
    >
      <ShortcutList
        list={[
          ...shortcutHelp(mac),
          { keys: mac ? ["⇧", " click"] : ["Shift", "click"], label: "Select a range of sandboxes in the list" },
          { keys: ["Esc"], label: "Close a dialog or a menu, or clear the filter" },
        ]}
      />
      <h3 className="shortcut-group">In a terminal</h3>
      <ShortcutList list={terminalHelp(mac)} />
      <p className="muted">
        A terminal and a display send all other keys to the sandbox. To use a shortcut, first select a part of the window that is not the terminal or the
        display. In a terminal, you can also press <kbd>{keyText(leaveKeys(mac), mac)}</kbd> first.
      </p>
    </Modal>
  );
}

function ShortcutList({ list }: { list: readonly ShortcutHelp[] }) {
  return (
    <dl className="shortcut-list">
      {list.map((s) => (
        <div key={s.label}>
          <dt>
            <kbd>{keyText(s.keys)}</kbd>
          </dt>
          <dd>{s.label}</dd>
        </div>
      ))}
    </dl>
  );
}

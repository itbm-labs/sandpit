// <CommandFold> shows the commands of the CLI that do the same as the
// "New sandbox" dialog, with a button that copies them.

import { useRef, useState } from "react";
import { keyText, modKey } from "../../lib/shortcuts.ts";
import type { Commands } from "./command.ts";

export interface CommandFoldProps {
  commands: Commands;
}

export function CommandFold({ commands }: CommandFoldProps) {
  const text = commands.lines.join("\n");
  const box = useRef<HTMLTextAreaElement>(null);
  // state is for one text only: a new command is not in the clipboard.
  const [state, setState] = useState<{ text: string; copied: boolean } | null>(null);
  const copy = () => {
    const el = box.current;
    if (!el) {
      return;
    }
    // The app gives a page no access to the clipboard, so that no page can
    // read it. A copy of the selected text needs no such access.
    el.focus();
    el.select();
    let copied = false;
    try {
      copied = document.execCommand("copy");
    } catch {
      // The text stays selected, and the message tells what to do.
    }
    setState({ text, copied });
  };
  return (
    <details className="fold" data-testid="cli-command">
      <summary>Show the command for the terminal</summary>
      <div className="fold-body">
        {commands.problem ? (
          <p className="muted">{commands.problem}</p>
        ) : (
          <>
            <label htmlFor="ns-command" className="help">
              {commands.lines.length > 1 ? "Run these commands in a terminal to make the same sandbox. When one of them fails, the next ones do not run." : "Run this command in a terminal to make the same sandbox."}
            </label>
            <textarea
              id="ns-command"
              ref={box}
              className="input mono cli-text"
              readOnly
              value={text}
              rows={Math.min(8, Math.max(2, commands.lines.length + Math.floor(text.length / 80)))}
              spellCheck={false}
              // The text is not a value of the form.
              onInput={(e) => e.stopPropagation()}
            />
            <div className="row">
              <button type="button" className="btn small" onClick={copy}>
                Copy
              </button>
              <span role="status" className="muted">
                {state?.text === text
                  ? state.copied
                    ? "The command is in the clipboard."
                    : `Sandpit cannot copy the text. It is selected: press ${keyText([modKey(), "C"])}.`
                  : ""}
              </span>
            </div>
          </>
        )}
      </div>
    </details>
  );
}

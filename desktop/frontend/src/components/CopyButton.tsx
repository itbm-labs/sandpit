// <CopyButton> copies a text that a table shows only in part.

import { useEffect, useRef, useState } from "react";
import { copyText } from "../lib/copy.ts";
import { showToast } from "../lib/toasts.ts";
import { Icon } from "./Icon.tsx";

/** DoneTime is the time that the button shows the mark of a copy in milliseconds. */
const DoneTime = 1500;

export interface CopyButtonProps {
  text: string;
  /** label names what the button copies, for example "the template reference". */
  label: string;
}

export function CopyButton({ text, label }: CopyButtonProps) {
  const [done, setDone] = useState(false);
  const timer = useRef(0);
  useEffect(() => () => window.clearTimeout(timer.current), []);
  const copy = () => {
    if (!copyText(text)) {
      showToast({ kind: "error", title: `Cannot copy ${label}`, message: "The app cannot write to the clipboard." });
      return;
    }
    setDone(true);
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => setDone(false), DoneTime);
  };
  return (
    <button type="button" className="copy-btn" onClick={copy} aria-label={`Copy ${label}`} title={done ? "Copied" : `Copy ${label}`}>
      <Icon name={done ? "done" : "copy"} />
    </button>
  );
}

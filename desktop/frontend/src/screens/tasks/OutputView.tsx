// <OutputView> shows the output of the agent of an attempt, or of its check.
// While the attempt runs, it gets the new output each second. The output is
// text of the guest: it shows as one cleaned text.

import { useCallback, useEffect, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { attempt as call } from "../../lib/call.ts";
import { copyText } from "../../lib/copy.ts";
import type { AppError } from "../../lib/errors.ts";
import { usePoll } from "../../lib/poll.ts";
import { TaskService } from "../../lib/services.ts";
import { cleanText } from "../../lib/text.ts";
import { showToast } from "../../lib/toasts.ts";
import { useOffline } from "./useTasks.tsx";

/** MaxOutput is the most characters that the page keeps: the end of a long output. */
export const MaxOutput = 1_000_000;

const LiveInterval = 1000;

export interface OutputViewProps {
  task: string;
  attempt: number;
  check: boolean;
  /** live tells that the attempt did not end. */
  live: boolean;
}

export function OutputView({ task, attempt, check, live }: OutputViewProps) {
  const offline = useOffline();
  const [text, setText] = useState<string | null>(null);
  const [cut, setCut] = useState(false);
  const [error, setError] = useState<AppError | null>(null);
  // done tells that the page has the output until the end of the attempt.
  const [done, setDone] = useState(false);
  const next = useRef(0);
  const box = useRef<HTMLPreElement>(null);
  const atEnd = useRef(true);
  const load = useCallback(
    async (signal: AbortSignal) => {
      const last = !live;
      const r = await call(TaskService.Log(task, attempt, check, next.current));
      if (signal.aborted) {
        return;
      }
      setError(r.error ?? null);
      if (r.error || !r.value) {
        return;
      }
      const l = r.value;
      next.current = l.next;
      const add = cleanText(l.text, { max: MaxOutput, multiline: true });
      setCut((c) => c || l.skipped > 0);
      setText((t) => (l.skipped > 0 ? add : (t ?? "") + add).slice(-MaxOutput));
      setDone(last);
    },
    [task, attempt, check, live],
  );
  usePoll(load, LiveInterval, !offline && !done);
  useEffect(() => {
    const el = box.current;
    if (el && atEnd.current && live) {
      el.scrollTop = el.scrollHeight;
    }
  }, [text, live]);
  const copy = () =>
    copyText(text ?? "")
      ? showToast({ kind: "ok", title: "The output is in the clipboard.", message: "It can have secrets. Read it before you share it." })
      : showToast({ kind: "error", title: "The app cannot write to the clipboard." });
  const long = cut || (text?.length ?? 0) >= MaxOutput;
  return (
    <div className="logs-tab" data-testid="output">
      <ErrorNote error={error} title="Cannot read the output" />
      {text === null ? (
        error ? null : (
          <p className="muted">Loading the output…</p>
        )
      ) : text === "" ? (
        <div className="empty" data-testid="output-empty">
          <p>
            <strong>No output{live ? " yet" : ""}.</strong>
          </p>
          <p>{check ? "The check runs after the agent ends." : live ? "The output of the agent shows here after its start." : "The agent wrote nothing."}</p>
        </div>
      ) : (
        <>
          <pre
            className="logs-box task-output"
            ref={box}
            tabIndex={0}
            role="log"
            aria-label={check ? "Output of the check" : "Output of the agent"}
            aria-live="off"
            onScroll={(e) => {
              const el = e.currentTarget;
              atEnd.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24;
            }}
            data-testid="output-text"
          >
            {text}
          </pre>
          <div className="row">
            <p className="hint muted grow">
              {long ? "The page shows only the end of the output. " : ""}The output can have secrets.{live ? " New output shows here at once." : ""}
            </p>
            <button type="button" className="btn small" onClick={copy}>
              Copy
            </button>
          </div>
        </>
      )}
    </div>
  );
}

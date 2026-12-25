// <BuildOutput> shows the output of a template build or a kit build as
// plain text, and follows new lines. The lines come from builder
// sandboxes: they show only as cleaned text.

import { useEffect, useMemo, useRef } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import type { AppError } from "../../lib/errors.ts";
import { plural } from "../../lib/format.ts";
import type { BuildInfo } from "../../lib/services.ts";
import { cleanText } from "../../lib/text.ts";
import { buildState, BuildStateText, type LogView, MaxBuildLines } from "./model.ts";

/** maxBuildLine is the longest output line that the screen shows. */
const maxBuildLine = 4096;

/** stateBadge are the badge styles of the build states. */
export const stateBadge: Record<string, string> = {
  running: "info",
  succeeded: "ok",
  failed: "bad",
  cancelled: "warn",
};

export interface BuildOutputProps {
  title: string;
  info: BuildInfo | null;
  log: LogView | null;
  error: AppError | null;
  onClose: () => void;
  /** heading is the element of the title, for the heading order of the page. The default is h3. */
  heading?: "h2" | "h3";
}

export function BuildOutput({ title, info, log, error, onClose, heading: Heading = "h3" }: BuildOutputProps) {
  const pre = useRef<HTMLPreElement>(null);
  const follow = useRef(true);
  const text = useMemo(() => (log ? log.lines.map((l) => cleanText(l, maxBuildLine)).join("\n") : ""), [log]);

  useEffect(() => {
    const el = pre.current;
    if (el && follow.current) {
      el.scrollTop = el.scrollHeight;
    }
  }, [text]);

  const onScroll = () => {
    const el = pre.current;
    if (el) {
      follow.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24;
    }
  };

  const st = info ? buildState(info) : null;
  return (
    <div className="tpl-output" data-testid="build-log" aria-label={`Output of ${title}`} role="region">
      <div className="tpl-output-head">
        <Heading>
          Output of <span className="mono">{title}</span>
        </Heading>
        {st ? (
          <span className={`badge ${stateBadge[st]}`} data-testid="build-log-state">
            {BuildStateText[st]}
          </span>
        ) : null}
        <button type="button" className="btn small" onClick={onClose}>
          Close
        </button>
      </div>
      <ErrorNote error={error} title="Cannot show the output" />
      {log && log.first > 0 ? (
        <p className="help">
          The app keeps the last {MaxBuildLines.toLocaleString("en-GB")} lines. {plural(log.first, "earlier line is", "earlier lines are")} not
          shown.
        </p>
      ) : null}
      {log?.gap ? <p className="help">Some lines are missing.</p> : null}
      {!log && !error ? <p className="muted">Loading the output…</p> : null}
      {log ? (
        <pre className="tpl-log" ref={pre} onScroll={onScroll} data-testid="build-log-text" tabIndex={0}>
          {text || "No output yet."}
        </pre>
      ) : null}
    </div>
  );
}

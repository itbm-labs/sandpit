// The Logs tab: the output of the agent and of the helper of the sandbox, as
// "sandpit logs" gives it. The lines of the agent are the text of its
// terminal, and the last of them are the screen that shows now. They change
// after the daemon gave them, so "follow" reads the last lines again and
// takes the place of the old ones.
//
// The output comes from the sandbox: it shows only through <Untrusted>.

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { copyText } from "../../lib/copy.ts";
import type { AppError } from "../../lib/errors.ts";
import { formatTime, plural } from "../../lib/format.ts";
import { usePoll } from "../../lib/poll.ts";
import { type api, SandboxService } from "../../lib/services.ts";
import { cleanText } from "../../lib/text.ts";
import { showError, showToast } from "../../lib/toasts.ts";
import { isRunning } from "./model.ts";

/** LogTail is the number of the last lines of each source that the tab shows. */
export const LogTail = 1000;

/** LogsInterval is the time between two reads while the tab follows a sandbox that runs. */
export const LogsInterval = 2000;

/** NoFollow is the interval while the tab does not follow: one day. */
const NoFollow = 86_400_000;

/** MaxLine is the longest line of the app (services.maxSandboxLogLine). */
const MaxLine = 4096;

/** Source selects the lines. "" shows all of them. */
type Source = "" | "agent" | "helper";

const sources: ReadonlyArray<{ value: Source; label: string }> = [
  { value: "", label: "All output" },
  { value: "agent", label: "Agent" },
  { value: "helper", label: "Helper" },
];

/** findLines returns the lines that have a text, with no difference between capital and small letters. */
export function findLines(lines: readonly api.SandboxLogEntry[], query: string): api.SandboxLogEntry[] {
  const q = query.trim().toLowerCase();
  return q === "" ? [...lines] : lines.filter((l) => l.message.toLowerCase().includes(q));
}

export function LogsTab({ sandbox: sb }: { sandbox: api.Sandbox }) {
  const id = sb.id;
  const [source, setSource] = useState<Source>("");
  const [follow, setFollow] = useState(true);
  const [query, setQuery] = useState("");
  const [lines, setLines] = useState<api.SandboxLogEntry[] | null>(null);
  const [cut, setCut] = useState(false);
  const [error, setError] = useState<AppError | null>(null);
  const [saving, setSaving] = useState(false);
  const box = useRef<HTMLDivElement>(null);
  const atEnd = useRef(true);
  // last is the text of the lines that show, so that an answer with no
  // change does not render them again.
  const last = useRef("");

  const wanted = useRef(source);
  const load = useCallback(
    async (signal: AbortSignal) => {
      const r = await attempt(SandboxService.Logs(id, source, LogTail));
      if (signal.aborted || wanted.current !== source) {
        return;
      }
      setError(r.error ?? null);
      if (r.value) {
        const text = JSON.stringify(r.value);
        if (text !== last.current) {
          last.current = text;
          setLines(r.value.lines ?? []);
          setCut(r.value.cut);
        }
      }
    },
    [id, source],
  );
  // The output of a sandbox that does not run does not change. A change of
  // the interval reads the lines at once.
  const refresh = usePoll(load, follow && isRunning(sb) ? LogsInterval : NoFollow);
  useEffect(() => {
    if (wanted.current !== source) {
      wanted.current = source;
      refresh();
    }
  }, [source, refresh]);

  const shown = useMemo(() => findLines(lines ?? [], query), [lines, query]);
  useEffect(() => {
    const el = box.current;
    if (el && atEnd.current) {
      el.scrollTop = el.scrollHeight;
    }
  }, [shown]);
  const onScroll = () => {
    const el = box.current;
    if (el) {
      atEnd.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24;
    }
  };

  const copy = () => {
    if (copyText(shown.map((l) => cleanText(l.message, { max: MaxLine, multiline: true })).join("\n"))) {
      showToast({ kind: "ok", title: `${plural(shown.length, "line is", "lines are")} in the clipboard.` });
    } else {
      showToast({ kind: "error", title: "Cannot copy the logs", message: "The app cannot write to the clipboard." });
    }
  };
  const save = async () => {
    setSaving(true);
    const r = await attempt(SandboxService.SaveLogs(id, source));
    setSaving(false);
    if (r.error) {
      showError("Cannot save the logs", r.error);
    } else if (r.value) {
      showToast({ kind: "ok", title: "The logs are in a file.", message: `${r.value}. They can have secrets. Read them before you share them.` });
    }
  };
  const count = lines?.length ?? 0;
  return (
    <div className="logs-tab" data-testid="logs-tab">
      <div className="tab-toolbar">
        <div className="segments" role="group" aria-label="Source of the lines">
          {sources.map((s) => (
            <button key={s.value} type="button" aria-pressed={source === s.value} onClick={() => setSource(s.value)} data-testid={`logs-${s.value || "all"}`}>
              {s.label}
            </button>
          ))}
        </div>
        <input
          type="search"
          className="input logs-search"
          placeholder="Search in the lines"
          aria-label="Search in the lines"
          value={query}
          maxLength={200}
          onChange={(e) => setQuery(e.target.value)}
          data-filter
          data-testid="logs-search"
        />
        <label className="check check-inline">
          <input type="checkbox" checked={follow} onChange={(e) => setFollow(e.target.checked)} data-testid="logs-follow" /> Follow the new lines
        </label>
        <span className="grow" />
        <button type="button" className="btn small" onClick={copy} disabled={shown.length === 0}>
          Copy
        </button>
        <button type="button" className="btn small" onClick={() => void save()} disabled={saving || count === 0}>
          Save…
        </button>
      </div>
      <ErrorNote error={error} title="Cannot read the logs" />
      {lines === null ? (
        error ? null : (
          <p className="muted">Loading the logs…</p>
        )
      ) : count === 0 ? (
        <div className="empty" data-testid="logs-empty">
          <p>
            <strong>No output yet.</strong>
          </p>
          <p>The output of the agent and of the helper of the sandbox shows here after the sandbox starts.</p>
        </div>
      ) : (
        <>
          <div className="logs-box" ref={box} onScroll={onScroll} role="log" aria-label="Output of the sandbox" aria-live="off" tabIndex={0} data-testid="logs-lines">
            {shown.length === 0 ? <p className="muted">No line has this text.</p> : null}
            {shown.map((l, i) => (
              <div key={i} className="logs-line" data-testid="logs-line">
                {source === "" ? <span className={`logs-source ${l.source === ("agent" as api.SandboxLogSource) ? "" : "muted"}`}>{cleanText(l.source, 16)}</span> : null}
                {l.time ? <span className="muted logs-time">{formatTime(l.time, true)}</span> : null}
                <Untrusted className="logs-text" value={l.message} max={MaxLine} multiline />
              </div>
            ))}
          </div>
          <p className="hint muted" data-testid="logs-count">
            {query.trim() ? `${shown.length} of ${plural(count, "line", "lines")}` : plural(count, "line", "lines")}.
            {cut ? ` The tab shows the last ${LogTail.toLocaleString("en-GB")} lines of each source. To get all lines, save the logs.` : ""} The output can have secrets.
          </p>
        </>
      )}
    </div>
  );
}

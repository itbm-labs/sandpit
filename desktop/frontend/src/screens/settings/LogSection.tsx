// The Daemon log part of the Settings screen. The log is a file, so the
// part also works when the daemon does not run. Follow reads the new lines
// every two seconds. Log lines can hold text from sandboxes: the part
// shows them only as text.

import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { formatTime } from "../../lib/format.ts";
import { usePoll } from "../../lib/poll.ts";
import { type logs, SystemService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { appendLines, levelBadge, type LogLevel, MaxLogLines, passes } from "./model.ts";
import { registerSection } from "./sections.ts";

/** Sizes of the log reads. */
export const LogRead = {
  /** tail is the number of lines of the first read. */
  tail: 500,
  /** batch is the most lines of one follow read. */
  batch: 1000,
  /** everyMs is the time between two follow reads. */
  everyMs: 2000,
} as const;

const levels: { value: LogLevel; label: string }[] = [
  { value: "all", label: "All lines" },
  { value: "info", label: "Info and higher" },
  { value: "warn", label: "Warnings and errors" },
  { value: "error", label: "Errors" },
];

export function LogSection() {
  const ids = useId();
  const [lines, setLines] = useState<logs.Line[]>([]);
  const [path, setPath] = useState("");
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState<AppError | null>(null);
  const [filter, setFilter] = useState<LogLevel>("all");
  const [follow, setFollow] = useState(true);
  const [note, setNote] = useState("");
  const offset = useRef(0);
  // gen changes at each full read, and reading tells that a full read
  // runs. A follow read does not start during a full read, and drops its
  // answer when a full read started after it, so that no line shows twice.
  const gen = useRef(0);
  const reading = useRef(false);
  const box = useRef<HTMLDivElement>(null);
  const atEnd = useRef(true);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const load = useCallback(async () => {
    const g = ++gen.current;
    reading.current = true;
    const r = await attempt(SystemService.Logs(LogRead.tail));
    if (!live.current || g !== gen.current) {
      return;
    }
    reading.current = false;
    if (r.error || !r.value) {
      setError(r.error ?? null);
      setLoaded(false);
      return;
    }
    setError(null);
    setNote("");
    setLines(appendLines([], r.value.lines));
    setPath(r.value.path);
    offset.current = r.value.offset;
    setLoaded(true);
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  usePoll(
    async () => {
      if (reading.current) {
        return;
      }
      const g = gen.current;
      const r = await attempt(SystemService.LogsAfter(offset.current, LogRead.batch));
      if (!live.current || !r.value || g !== gen.current) {
        return;
      }
      const page = r.value;
      offset.current = page.offset;
      if (page.reset) {
        setLines(appendLines([], page.lines));
        setNote("The log file started again, for example after a rotation.");
      } else if (page.lines && page.lines.length > 0) {
        setLines((old) => appendLines(old, page.lines));
      }
    },
    LogRead.everyMs,
    follow && loaded,
  );

  const shown = useMemo(() => lines.filter((l) => passes(l, filter)), [lines, filter]);

  useEffect(() => {
    const el = box.current;
    if (el && follow && atEnd.current) {
      el.scrollTop = el.scrollHeight;
    }
  }, [shown, follow]);

  const onScroll = () => {
    const el = box.current;
    if (el) {
      atEnd.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24;
    }
  };

  return (
    <section className="settings-part" aria-labelledby={`${ids}-title`} data-testid="settings-log">
      <h2 id={`${ids}-title`}>Daemon log</h2>
      <div className="row settings-buttons">
        <label htmlFor={`${ids}-level`}>Show</label>
        <select
          id={`${ids}-level`}
          className="input settings-short"
          value={filter}
          onChange={(e) => setFilter(e.target.value as LogLevel)}
          data-testid="log-level"
        >
          {levels.map((l) => (
            <option key={l.value} value={l.value}>
              {l.label}
            </option>
          ))}
        </select>
        <label className="settings-check">
          <input type="checkbox" checked={follow} onChange={(e) => setFollow(e.target.checked)} data-testid="log-follow" /> Follow the new
          lines
        </label>
        <button type="button" className="btn" onClick={() => void load()}>
          Reload
        </button>
      </div>
      <ErrorNote error={error} title="Cannot read the daemon log" />
      {note ? <p className="help">{note}</p> : null}
      {loaded ? (
        <>
          <p className="help" data-testid="log-count">
            {shown.length === lines.length ? `${lines.length} lines` : `${shown.length} of ${lines.length} lines`}. The part keeps the last{" "}
            {MaxLogLines.toLocaleString("en-GB")} lines.
          </p>
          <div className="settings-log" ref={box} onScroll={onScroll} role="log" tabIndex={0} data-testid="log-lines">
            {shown.length === 0 ? <p className="muted">No lines.</p> : null}
            {shown.map((l, i) => (
              <LogLine key={i} line={l} />
            ))}
          </div>
          {path ? (
            <p className="help">
              The log file is{" "}
              <span className="mono">
                <Untrusted value={path} max={Limits.path} />
              </span>
              .
            </p>
          ) : null}
        </>
      ) : !error ? (
        <p className="muted">Loading the log…</p>
      ) : null}
    </section>
  );
}

function LogLine({ line }: { line: logs.Line }) {
  const level = cleanText(line.level ?? "", 8).toUpperCase();
  const fields = (line.fields ?? []).map((f) => `${cleanText(f.key, 64)}=${cleanText(f.value, 500)}`).join(" ");
  return (
    <div className="settings-log-line" data-testid="log-line" data-level={level}>
      <span className="muted settings-log-time">{line.time ? formatTime(line.time, true) || cleanText(line.time, 40) : ""}</span>
      {level ? <span className={`badge ${levelBadge(level)} settings-log-level`}>{level}</span> : null}
      <span className="settings-log-msg">
        <Untrusted value={line.message} max={Limits.message} />
        {fields ? <span className="muted"> {fields}</span> : null}
      </span>
    </div>
  );
}

registerSection({ id: "log", title: "Daemon log", order: 50, component: LogSection });

// The table of the Sandboxes screen. Every text of a sandbox comes from the
// daemon, so it shows through <Untrusted>. Links use the sandbox ID, encoded
// into the route.
//
// A job of the app that makes a sandbox has a row too: before the daemon
// has the sandbox, and after the job failed, so that the user can try again.
//
// A click on a header sorts the list. The box in a row selects the sandbox
// for the actions over the list (ListBar.tsx).

import { type RefObject, useEffect, useLayoutEffect, useRef, useState } from "react";
import { AgentBadge } from "../../components/AgentBadge.tsx";
import { jobPath } from "../../components/JobWatch.tsx";
import { Menu } from "../../components/Menu.tsx";
import { ProgressBar } from "../../components/ProgressBar.tsx";
import { StateBadge } from "../../components/StateBadge.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { formatBytes, formatPercent, nameClass } from "../../lib/format.ts";
import { isDone, type JobItem, jobName, jobPercent, phaseTitle, phaseWord, progressText, sandboxJob } from "../../lib/jobs.ts";
import { href, pathFor } from "../../lib/router.ts";
import type { api, SandboxRow } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { columnsFor, dropColumns, type ListView, maxDrop, nextSort, setListView, type SortKey } from "./list.ts";
import { type Action, canDo, editorTitle, hostFolder, Offline, startOrStop } from "./model.ts";
import "./sandboxes.css";

/** JobAction is an action of the row of a job. */
export type JobAction = "cancel" | "retry" | "dismiss";

export interface SandboxTableProps {
  rows: readonly SandboxRow[];
  /** jobs are the jobs that make a sandbox: the ones that run, and the ones that failed. */
  jobs: readonly JobItem[];
  onJob: (action: JobAction, job: JobItem) => void;
  /** loaded is false until the first list. */
  loaded: boolean;
  /** busy maps a sandbox ID to the action of the app that runs, for example "Stopping". */
  busy: Readonly<Record<string, string>>;
  onAction: (action: Action, sb: api.Sandbox) => void;
  view: ListView;
  /** filtered tells that the filter hides each sandbox and job. */
  filtered: boolean;
  onClearFilter: () => void;
  /** selected has the IDs of the selected sandboxes. */
  selected: ReadonlySet<string>;
  /** onSelect changes the box of a row. With range, also the rows to the last one. */
  onSelect: (id: string, on: boolean, range: boolean) => void;
  onSelectAll: (on: boolean) => void;
  /**
   * ssh tells that the preference "Open the editor in the sandbox"
   * is on: then a sandbox with no host folder can open in an editor.
   */
  ssh?: boolean;
  /** offline tells that the daemon does not answer: then no action can work. */
  offline?: boolean;
}

const modeLabels: Record<string, string> = {
  review: "review",
  clone: "clone",
  mountless: "no folder",
};

const labels: Record<SortKey, string> = {
  name: "Name",
  agent: "Agent",
  folder: "Workspace",
  backend: "Backend",
  state: "State",
  cpu: "CPU",
  memory: "Memory",
};

/** useWidth returns the width of an element in pixels, or Infinity while it is not known. */
function useWidth(ref: RefObject<HTMLElement | null>): number {
  const [width, setWidth] = useState(Infinity);
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el || typeof ResizeObserver === "undefined") {
      return;
    }
    setWidth(el.clientWidth);
    const ro = new ResizeObserver(() => setWidth(el.clientWidth));
    ro.observe(el);
    return () => ro.disconnect();
  }, [ref]);
  return width;
}

/**
 * useDrop returns the number of the less important columns that must go away
 * at a width, because the rest is still too wide, for example with a larger
 * font or long names. A new width or number of lines starts again with all
 * columns.
 */
function useDrop(ref: RefObject<HTMLElement | null>, width: number, rows: readonly unknown[], lines: number): number {
  const key = `${width}/${lines}`;
  const [fit, setFit] = useState({ key, drop: 0 });
  const drop = fit.key === key ? fit.drop : 0;
  useLayoutEffect(() => {
    const el = ref.current;
    if (el && drop < maxDrop && el.scrollWidth > el.clientWidth) {
      setFit({ key, drop: drop + 1 });
    }
    // Other rows can need more room.
  }, [ref, key, drop, rows]);
  return drop;
}

export function SandboxTable(props: SandboxTableProps) {
  const { rows, jobs, onJob, loaded, busy, onAction, view, filtered, onClearFilter, selected, onSelect, onSelectAll, ssh = false, offline = false } = props;
  const alone = jobs.filter((j) => !j.sandbox || !rows.some((r) => r.sandbox.id === j.sandbox));
  const count = rows.filter((r) => selected.has(r.sandbox.id)).length;
  const wrap = useRef<HTMLDivElement>(null);
  const width = useWidth(wrap);
  const columns = dropColumns(columnsFor(width), useDrop(wrap, width, rows, rows.length + alone.length));
  return (
    <div className="table-wrap sandboxes" ref={wrap}>
      <table className="table" data-testid="sandboxes-table">
        <thead>
          <tr>
            {columns.map((c) => (
              <th
                key={c}
                scope="col"
                className={c === "cpu" || c === "memory" ? "num" : undefined}
                aria-sort={view.sort !== c ? undefined : view.down ? "descending" : "ascending"}
              >
                <span className="th">
                  {c === "name" ? <SelectAll count={count} total={rows.length} onSelectAll={onSelectAll} /> : null}
                  <button type="button" className="th-sort" onClick={() => setListView(nextSort(view, c))}>
                    {labels[c]}
                  </button>
                </span>
              </th>
            ))}
            <th scope="col" className="num actions-cell">
              <span className="muted">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {alone.map((j) => (
            <JobRow key={j.id} job={j} columns={columns} onJob={onJob} offline={offline} />
          ))}
          {rows.map((row) => (
            <Row
              key={row.sandbox.id}
              row={row}
              columns={columns}
              job={sandboxJob(jobs, row.sandbox.id)}
              onJob={onJob}
              busy={busy[row.sandbox.id] ?? ""}
              onAction={onAction}
              selected={selected.has(row.sandbox.id)}
              onSelect={onSelect}
              ssh={ssh}
              offline={offline}
            />
          ))}
          {rows.length === 0 && alone.length === 0 ? (
            <tr>
              <td colSpan={columns.length + 1} className="empty" data-testid="sandboxes-empty">
                {!loaded ? (
                  "Loading…"
                ) : filtered ? (
                  <>
                    <p>No sandbox matches the filter.</p>
                    <button type="button" className="btn small" onClick={onClearFilter}>
                      Clear the filter
                    </button>
                  </>
                ) : (
                  "You have no sandboxes."
                )}
              </td>
            </tr>
          ) : null}
        </tbody>
      </table>
    </div>
  );
}

/** SelectAll is the box in the header. It selects each sandbox that shows. */
function SelectAll({ count, total, onSelectAll }: { count: number; total: number; onSelectAll: SandboxTableProps["onSelectAll"] }) {
  const ref = useRef<HTMLInputElement>(null);
  useEffect(() => {
    if (ref.current) {
      ref.current.indeterminate = count > 0 && count < total;
    }
  }, [count, total]);
  return (
    <input
      ref={ref}
      type="checkbox"
      className="row-select"
      checked={total > 0 && count === total}
      disabled={total === 0}
      onChange={(e) => onSelectAll(e.target.checked)}
      aria-label="Select all sandboxes in the list"
    />
  );
}

/** JobState shows the phase and the progress of a job that runs. */
function JobState({ job }: { job: JobItem }) {
  const text = progressText(job);
  return (
    <div className="job-state" data-testid="job-state">
      <span>
        <span className="badge info">{phaseWord(job)}</span>
      </span>
      <ProgressBar percent={job.cancelling ? null : jobPercent(job)} label={phaseTitle(job, job.phase)} text={text} />
      {text && !job.cancelling ? <span className="muted">{text}</span> : null}
    </div>
  );
}

function CancelButton({ job, name, onJob }: { job: JobItem; name: string; onJob: SandboxTableProps["onJob"] }) {
  return (
    <button type="button" className="btn small" disabled={job.cancelling} onClick={() => onJob("cancel", job)} aria-label={`Cancel the new sandbox ${name}`}>
      {job.cancelling ? "Cancelling…" : "Cancel"}
    </button>
  );
}

interface JobRowProps {
  job: JobItem;
  columns: readonly SortKey[];
  onJob: SandboxTableProps["onJob"];
  offline: boolean;
}

function JobRow({ job, columns, onJob, offline }: JobRowProps) {
  const label = jobName(job);
  const name = cleanText(label, 64);
  return (
    <tr data-testid="job-row" data-id={job.id} data-state={job.state}>
      <td>
        <a href={href(jobPath(job))} className={nameClass(label)}>
          <Untrusted value={label} max={64} />
        </a>
      </td>
      <td className="nowrap">
        <span className="cell-clip narrow">
          <Untrusted value={job.agent} max={40} />
        </span>
      </td>
      {columns.includes("folder") ? (
        <td>
          <span className="cell-clip mono">
            <Untrusted value={job.folder} max={Limits.path} empty="No folder" />
          </span>
        </td>
      ) : null}
      {columns.includes("backend") ? <td className="muted">-</td> : null}
      <td colSpan={columns.length - columns.indexOf("state")}>
        {isDone(job) ? (
          <>
            <span className="badge bad">Not created</span>{" "}
            <span className="muted">
              <Untrusted value={job.error?.message} max={160} />
            </span>
          </>
        ) : (
          <JobState job={job} />
        )}
      </td>
      <td className="actions-cell">
        <div className="actions">
          {isDone(job) ? (
            <>
              <button
                type="button"
                className="btn small"
                disabled={offline}
                onClick={() => onJob("retry", job)}
                aria-label={`Try to create ${name} again`}
                title={offline ? Offline : undefined}
              >
                Try again
              </button>
              <button type="button" className="btn small" onClick={() => onJob("dismiss", job)} aria-label={`Remove ${name} from the list`}>
                Close
              </button>
            </>
          ) : (
            <CancelButton job={job} name={name} onJob={onJob} />
          )}
        </div>
      </td>
    </tr>
  );
}

interface RowProps {
  row: SandboxRow;
  columns: readonly SortKey[];
  /** job is the job that makes the sandbox now, or null. */
  job: JobItem | null;
  onJob: SandboxTableProps["onJob"];
  busy: string;
  onAction: SandboxTableProps["onAction"];
  selected: boolean;
  onSelect: SandboxTableProps["onSelect"];
  ssh: boolean;
  offline: boolean;
}

function Row({ row, columns, job, onJob, busy, onAction, selected, onSelect, ssh, offline }: RowProps) {
  const sb = row.sandbox;
  const name = cleanText(sb.name, 64);
  const folder = hostFolder(sb);
  const mode = typeof sb.mode === "string" ? modeLabels[sb.mode] : undefined;
  const toggle = startOrStop(sb);
  const isBusy = busy !== "";
  const memLimit = sb.resources?.memory_bytes ? `Limit: ${formatBytes(sb.resources.memory_bytes)}` : undefined;
  const cpuLimit = sb.resources?.cpus ? `Limit: ${sb.resources.cpus} CPUs` : undefined;
  const act = (a: Action) => () => onAction(a, sb);
  const can = (a: Action, viaSSH = false) => !offline && canDo(a, sb, isBusy, viaSSH);
  return (
    <tr data-testid="sandbox-row" data-id={sb.id} className={selected ? "selected" : undefined}>
      <td>
        <div className="name-cell">
          <input
            type="checkbox"
            className="row-select"
            checked={selected}
            onChange={(e) => onSelect(sb.id, e.target.checked, e.nativeEvent instanceof MouseEvent && e.nativeEvent.shiftKey)}
            aria-label={`Select ${name}`}
          />
          <div>
            <a href={href(pathFor("/sandboxes/:id", { id: sb.id }))} className={nameClass(sb.name)} data-testid="sandbox-name">
              <Untrusted value={sb.name} max={64} />
            </a>{" "}
            {mode ? <span className="badge">{mode}</span> : null}
          </div>
        </div>
      </td>
      <td className="nowrap">
        <span className="cell-clip narrow">
          <Untrusted value={sb.agent} max={40} />
        </span>
      </td>
      {columns.includes("folder") ? (
        <td data-testid="sandbox-folder">
          <span className="cell-clip mono">
            <Untrusted value={folder} max={Limits.path} empty="No folder" />
          </span>
        </td>
      ) : null}
      {columns.includes("backend") ? (
        <td className="nowrap" data-testid="sandbox-backend">
          <span className="cell-clip narrow">
            <Untrusted value={sb.backend} max={32} />
          </span>
        </td>
      ) : null}
      <td className="nowrap" data-testid="sandbox-state">
        {job ? <JobState job={job} /> : isBusy ? <span className="badge info">{busy}…</span> : <StateBadge state={sb.state} detail={sb.error} />}
        {job ? null : (
          <div className="agent-line">
            <AgentBadge sandbox={sb} since />
          </div>
        )}
      </td>
      {columns.includes("cpu") ? (
        <td className="num" title={cpuLimit} data-testid="sandbox-cpu">
          {row.cpu_percent !== undefined && row.cpu_percent !== null ? formatPercent(row.cpu_percent) : <span className="muted">-</span>}
        </td>
      ) : null}
      {columns.includes("memory") ? (
        <td className="num" title={memLimit} data-testid="sandbox-memory">
          {sb.memory_usage_bytes !== undefined && sb.memory_usage_bytes !== null ? (
            formatBytes(sb.memory_usage_bytes)
          ) : (
            <span className="muted">-</span>
          )}
        </td>
      ) : null}
      <td className="actions-cell">
        <div className="actions">
          <button
            type="button"
            className="btn small"
            disabled={!can("terminal")}
            onClick={act("terminal")}
            aria-label={`Open a terminal in ${name}`}
            title={offline ? Offline : can("terminal") ? "Open a terminal" : job ? "Wait until the sandbox runs" : "Start the sandbox first"}
          >
            Terminal
          </button>
          {job ? (
            <CancelButton job={job} name={name} onJob={onJob} />
          ) : (
            <button
              type="button"
              className="btn small"
              disabled={!can(toggle)}
              onClick={act(toggle)}
              title={offline ? Offline : undefined}
              aria-label={`${toggle === "stop" ? "Stop" : "Start"} ${name}`}
            >
              {toggle === "stop" ? "Stop" : "Start"}
            </button>
          )}
          <Menu
            label="More"
            ariaLabel={`More actions for ${name}`}
            items={[
              {
                label: "Open the folder",
                onSelect: act("folder"),
                disabled: !can("folder"),
                title: offline ? Offline : folder ? undefined : "The sandbox has no folder on the host",
              },
              {
                label: "Open in an editor",
                onSelect: act("editor"),
                disabled: !can("editor", ssh),
                title: offline ? Offline : editorTitle(sb, ssh),
              },
              { label: "Remove…", onSelect: act("remove"), disabled: !can("remove"), danger: true, title: offline ? Offline : undefined },
            ]}
          />
        </div>
      </td>
    </tr>
  );
}

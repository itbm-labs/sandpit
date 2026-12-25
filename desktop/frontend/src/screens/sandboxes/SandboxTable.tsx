// The table of the Sandboxes screen. Every text of a sandbox comes from the
// daemon, so it shows through <Untrusted>. Links use the sandbox ID, encoded
// into the route.
//
// A job of the app that makes a sandbox has a row too: before the daemon
// has the sandbox, and after the job failed, so that the user can try again.

import { jobPath } from "../../components/JobWatch.tsx";
import { Menu } from "../../components/Menu.tsx";
import { ProgressBar } from "../../components/ProgressBar.tsx";
import { StateBadge } from "../../components/StateBadge.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { formatBytes, formatPercent } from "../../lib/format.ts";
import { isDone, type JobItem, jobName, jobPercent, phaseTitle, phaseWord, progressText, sandboxJob } from "../../lib/jobs.ts";
import { href, pathFor } from "../../lib/router.ts";
import type { api, SandboxRow } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { type Action, canDo, editorTitle, hostFolder, startOrStop } from "./model.ts";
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
  /**
   * ssh tells that the preference "Open VS Code and Cursor in the sandbox"
   * is on: then a sandbox with no host folder can open in an editor.
   */
  ssh?: boolean;
}

const modeLabels: Record<string, string> = {
  review: "review",
  clone: "clone",
  mountless: "no folder",
};

export function SandboxTable({ rows, jobs, onJob, loaded, busy, onAction, ssh = false }: SandboxTableProps) {
  const alone = jobs.filter((j) => !j.sandbox || !rows.some((r) => r.sandbox.id === j.sandbox));
  return (
    <div className="table-wrap">
      <table className="table" data-testid="sandboxes-table">
        <thead>
          <tr>
            <th scope="col">Name</th>
            <th scope="col">Agent</th>
            <th scope="col">Workspace</th>
            <th scope="col">Backend</th>
            <th scope="col">State</th>
            <th scope="col" className="num">
              CPU
            </th>
            <th scope="col" className="num">
              Memory
            </th>
            <th scope="col" className="num">
              <span className="muted">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {alone.map((j) => (
            <JobRow key={j.id} job={j} onJob={onJob} />
          ))}
          {rows.map((row) => (
            <Row
              key={row.sandbox.id}
              row={row}
              job={sandboxJob(jobs, row.sandbox.id)}
              onJob={onJob}
              busy={busy[row.sandbox.id] ?? ""}
              onAction={onAction}
              ssh={ssh}
            />
          ))}
          {rows.length === 0 && alone.length === 0 ? (
            <tr>
              <td colSpan={8} className="empty" data-testid="sandboxes-empty">
                {loaded ? "You have no sandboxes." : "Loading…"}
              </td>
            </tr>
          ) : null}
        </tbody>
      </table>
    </div>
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

function JobRow({ job, onJob }: { job: JobItem; onJob: SandboxTableProps["onJob"] }) {
  const label = jobName(job);
  const name = cleanText(label, 64);
  return (
    <tr data-testid="job-row" data-id={job.id} data-state={job.state}>
      <td>
        <a href={href(jobPath(job))} className="cell-clip name">
          <Untrusted value={label} max={64} />
        </a>
      </td>
      <td className="nowrap">
        <span className="cell-clip narrow">
          <Untrusted value={job.agent} max={40} />
        </span>
      </td>
      <td>
        <span className="cell-clip mono">
          <Untrusted value={job.folder} max={Limits.path} empty="No folder" />
        </span>
      </td>
      <td className="muted">-</td>
      <td colSpan={3}>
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
      <td>
        <div className="actions">
          {isDone(job) ? (
            <>
              <button type="button" className="btn small" onClick={() => onJob("retry", job)} aria-label={`Try to create ${name} again`}>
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
  /** job is the job that makes the sandbox now, or null. */
  job: JobItem | null;
  onJob: SandboxTableProps["onJob"];
  busy: string;
  onAction: SandboxTableProps["onAction"];
  ssh: boolean;
}

function Row({ row, job, onJob, busy, onAction, ssh }: RowProps) {
  const sb = row.sandbox;
  const name = cleanText(sb.name, 64);
  const folder = hostFolder(sb);
  const mode = typeof sb.mode === "string" ? modeLabels[sb.mode] : undefined;
  const toggle = startOrStop(sb);
  const isBusy = busy !== "";
  const memLimit = sb.resources?.memory_bytes ? `Limit: ${formatBytes(sb.resources.memory_bytes)}` : undefined;
  const cpuLimit = sb.resources?.cpus ? `Limit: ${sb.resources.cpus} CPUs` : undefined;
  const act = (a: Action) => () => onAction(a, sb);
  return (
    <tr data-testid="sandbox-row" data-id={sb.id}>
      <td>
        <a href={href(pathFor("/sandboxes/:id", { id: sb.id }))} className="cell-clip name" data-testid="sandbox-name">
          <Untrusted value={sb.name} max={64} />
        </a>
        {mode ? <span className="badge mode">{mode}</span> : null}
      </td>
      <td className="nowrap">
        <span className="cell-clip narrow">
          <Untrusted value={sb.agent} max={40} />
        </span>
      </td>
      <td>
        <span className="cell-clip mono">
          <Untrusted value={folder} max={Limits.path} empty="No folder" />
        </span>
      </td>
      <td className="nowrap">
        <span className="cell-clip narrow">
          <Untrusted value={sb.backend} max={32} />
        </span>
      </td>
      <td className="nowrap">
        {job ? <JobState job={job} /> : isBusy ? <span className="badge info">{busy}…</span> : <StateBadge state={sb.state} detail={sb.error} />}
      </td>
      <td className="num" title={cpuLimit} data-testid="sandbox-cpu">
        {row.cpu_percent !== undefined && row.cpu_percent !== null ? formatPercent(row.cpu_percent) : <span className="muted">-</span>}
      </td>
      <td className="num" title={memLimit} data-testid="sandbox-memory">
        {sb.memory_usage_bytes !== undefined && sb.memory_usage_bytes !== null ? (
          formatBytes(sb.memory_usage_bytes)
        ) : (
          <span className="muted">-</span>
        )}
      </td>
      <td>
        <div className="actions">
          <button
            type="button"
            className="btn small"
            disabled={!canDo("terminal", sb, isBusy)}
            onClick={act("terminal")}
            aria-label={`Open a terminal in ${name}`}
            title={canDo("terminal", sb, isBusy) ? "Open a terminal" : job ? "Wait until the sandbox runs" : "Start the sandbox first"}
          >
            Terminal
          </button>
          {job ? (
            <CancelButton job={job} name={name} onJob={onJob} />
          ) : (
            <button
              type="button"
              className="btn small"
              disabled={!canDo(toggle, sb, isBusy)}
              onClick={act(toggle)}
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
                disabled: !canDo("folder", sb, isBusy),
                title: folder ? undefined : "The sandbox has no folder on the host",
              },
              {
                label: "Open in an editor",
                onSelect: act("editor"),
                disabled: !canDo("editor", sb, isBusy, ssh),
                title: editorTitle(sb, ssh),
              },
              { label: "Remove…", onSelect: act("remove"), disabled: !canDo("remove", sb, isBusy), danger: true },
            ]}
          />
        </div>
      </td>
    </tr>
  );
}

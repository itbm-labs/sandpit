// The table of the Sandboxes screen. Every text of a sandbox comes from the
// daemon, so it shows through <Untrusted>. Links use the sandbox ID, encoded
// into the route.

import { AgentBadge } from "../../components/AgentBadge.tsx";
import { Menu } from "../../components/Menu.tsx";
import { StateBadge } from "../../components/StateBadge.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { formatBytes, formatPercent } from "../../lib/format.ts";
import { href, pathFor } from "../../lib/router.ts";
import type { api, SandboxRow } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { type Action, canDo, editorTitle, hostFolder, startOrStop } from "./model.ts";

export interface SandboxTableProps {
  rows: readonly SandboxRow[];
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

export function SandboxTable({ rows, loaded, busy, onAction, ssh = false }: SandboxTableProps) {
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
          {rows.map((row) => (
            <Row key={row.sandbox.id} row={row} busy={busy[row.sandbox.id] ?? ""} onAction={onAction} ssh={ssh} />
          ))}
          {rows.length === 0 ? (
            <tr>
              <td colSpan={8} className="empty" data-testid="sandboxes-empty">
                {loaded ? (
                  <>
                    You have no sandboxes. Select <strong>New sandbox</strong>, or run <code>sandpit run claude .</code> in a project
                    folder.
                  </>
                ) : (
                  "Loading…"
                )}
              </td>
            </tr>
          ) : null}
        </tbody>
      </table>
    </div>
  );
}

function Row({ row, busy, onAction, ssh }: { row: SandboxRow; busy: string; onAction: SandboxTableProps["onAction"]; ssh: boolean }) {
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
        {isBusy ? <span className="badge info">{busy}…</span> : <StateBadge state={sb.state} detail={sb.error} />}{" "}
        <AgentBadge sandbox={sb} />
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
            title={canDo("terminal", sb, isBusy) ? "Open a terminal" : "Start the sandbox first"}
          >
            Terminal
          </button>
          <button
            type="button"
            className="btn small"
            disabled={!canDo(toggle, sb, isBusy)}
            onClick={act(toggle)}
            aria-label={`${toggle === "stop" ? "Stop" : "Start"} ${name}`}
          >
            {toggle === "stop" ? "Stop" : "Start"}
          </button>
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

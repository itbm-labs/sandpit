// The Tasks screen (/tasks): prompts that run in more than one sandbox at the
// same time. /tasks/:id compares the attempts of a task, and
// /tasks/:id/:attempt/:view shows the changes or the output of one.
//
// The names, the errors and the outputs come from a sandbox or from the
// daemon, so they show only as cleaned text.

import { Ago } from "../../components/Ago.tsx";
import { Menu, type MenuItem } from "../../components/Menu.tsx";
import { Page } from "../../components/Page.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { isCode } from "../../lib/errors.ts";
import { plural } from "../../lib/format.ts";
import { href } from "../../lib/router.ts";
import type { api } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import type { ScreenProps } from "../../routes.tsx";
import { AttemptPage } from "./AttemptPage.tsx";
import { agentNames, folderOf, taskBadge, taskSummary } from "./model.ts";
import { TaskPage, TasksError } from "./TaskPage.tsx";
import { type TaskActions, taskPath, useTaskActions, useTaskList } from "./useTasks.tsx";
import "../sandbox/sandbox.css";
import "./tasks.css";

function rowItems(t: api.Task, actions: TaskActions): MenuItem[] {
  return [
    { label: "Run again…", onSelect: () => actions.again(t) },
    { label: "Stop", disabled: !t.active || actions.busy, onSelect: () => actions.stop(t) },
    { label: "Remove…", danger: true, onSelect: () => actions.remove(t) },
  ];
}

function TaskList() {
  const { list, error, offline, reload } = useTaskList();
  const actions = useTaskActions(reload);
  const old = isCode(error, "not_implemented");
  const active = (list ?? []).filter((t) => t.active).length;
  return (
    <Page
      title="Tasks"
      testId="screen-tasks"
      subtitle={
        list && list.length > 0
          ? `${plural(list.length, "task", "tasks")}${active > 0 ? `, ${active} running` : ""}`
          : !list && !error && !offline
            ? "Loading the tasks…"
            : offline && !list
              ? "The daemon does not run."
              : "One prompt in more than one sandbox"
      }
      actions={
        old ? null : (
          <button type="button" className="btn primary" onClick={actions.start} disabled={offline} data-testid="new-task-open">
            New task
          </button>
        )
      }
    >
      {error && !offline ? <TasksError error={error} title="Cannot load the tasks" /> : null}
      {list && list.length === 0 && !error ? (
        <div className="empty" data-testid="tasks-empty">
          <p>
            <strong>No tasks yet.</strong>
          </p>
          <p>A task gives the same work to one or more agents, each in a sandbox of its own. You then compare the results and take the best one.</p>
          <button type="button" className="btn primary" onClick={actions.start} disabled={offline}>
            New task
          </button>
        </div>
      ) : null}
      {list && list.length > 0 ? (
        <div className="table-wrap">
          <table className="table" data-low="4" data-mid="3" data-testid="tasks-table">
            <thead>
              <tr>
                <th scope="col">Task</th>
                <th scope="col">State</th>
                <th scope="col">Agents</th>
                <th scope="col">Folder</th>
                <th scope="col">Start</th>
                <th scope="col" className="num actions-cell">
                  <span className="muted">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {list.map((t) => {
                const name = cleanText(t.name, 64);
                const badge = taskBadge(t);
                return (
                  <tr key={t.id} data-testid="task-row" data-id={t.id}>
                    <td>
                      <a className="task-name" href={href(taskPath(t))}>
                        {name}
                      </a>
                      <span className="task-prompt sub">
                        <Untrusted value={t.prompt.trim().split("\n")[0]} max={160} />
                      </span>
                    </td>
                    <td>
                      <span className={`badge ${badge.style}`} data-testid="task-state">
                        {badge.text}
                      </span>
                      <span className="sub task-states">{taskSummary(t)}</span>
                    </td>
                    <td>
                      <span className="cell-clip narrow">{cleanText(agentNames(t).join(", "), 120)}</span>
                    </td>
                    <td>
                      <span className="cell-clip mono" title={cleanText(folderOf(t), Limits.path)}>
                        <Untrusted value={folderOf(t)} max={Limits.path} />
                      </span>
                    </td>
                    <td>
                      <Ago value={t.created_at} />
                    </td>
                    <td className="actions-cell">
                      <div className="actions">
                        <Menu label="More" ariaLabel={`More actions for ${name}`} items={rowItems(t, actions)} disabled={offline} />
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      ) : null}
      {actions.dialogs}
    </Page>
  );
}

export default function TasksScreen({ params }: ScreenProps) {
  if (!params.id) {
    return <TaskList />;
  }
  if (!params.attempt) {
    return <TaskPage key={params.id} id={params.id} />;
  }
  return <AttemptPage key={params.id} id={params.id} number={Number(params.attempt)} view={params.view ?? "changes"} />;
}

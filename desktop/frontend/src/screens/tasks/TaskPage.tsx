// The page of a task (/tasks/:id): the attempts side by side, with the
// result of the check, the time, the changes and the tokens of each one.

import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Menu, type MenuItem } from "../../components/Menu.tsx";
import { Page } from "../../components/Page.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { type AppError, isCode } from "../../lib/errors.ts";
import { formatTime, plural } from "../../lib/format.ts";
import { href, navigate, pathFor } from "../../lib/router.ts";
import type { api } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { formatTokens } from "../../lib/usage.ts";
import { agentTime, checkBadge, folderOf, formatSpan, isEnd, stateBadge, taskBadge } from "./model.ts";
import { type TaskActions, useTask, useTaskActions } from "./useTasks.tsx";

const taskCrumbs = [{ label: "Tasks", path: "/tasks" }] as const;

/** attemptPath returns the page of an attempt. */
export const attemptPath = (task: string, attempt: number, view: string) => pathFor("/tasks/:id/:attempt/:view", { id: task, attempt: String(attempt), view });

/** pickItems are the two ways to take the result of an attempt. */
export function pickItems(t: api.Task, a: api.TaskAttempt, actions: TaskActions): MenuItem[] {
  return [
    { label: "Make a branch…", onSelect: () => actions.pick(t, a) },
    {
      label: "Open a pull request…",
      onSelect: () => actions.pull(t, a),
      disabled: !a.sandbox_id,
      title: a.sandbox_id ? undefined : "The sandbox of the attempt is gone. Make a branch, and push it yourself.",
    },
  ];
}

/** TasksError shows an error of the calls. An older daemon has no tasks. */
export function TasksError({ error, title }: { error: AppError; title: string }) {
  if (!isCode(error, "not_implemented")) {
    return <ErrorNote error={error} title={title} />;
  }
  return (
    <div className="note info" role="status" data-testid="tasks-old">
      <p>
        This version of the daemon cannot run tasks. Update Sandpit, and start the daemon again. See <a href={href("/settings/updates")}>Updates</a>.
      </p>
    </div>
  );
}

/** TaskGone tells that the daemon does not have the task any more. */
export function TaskGone() {
  return (
    <div className="note info" role="status" data-testid="task-gone">
      <p>
        The task is not there any more. Go back to the <a href={href("/tasks")}>Tasks</a>.
      </p>
    </div>
  );
}

function moreItems(t: api.Task, a: api.TaskAttempt, actions: TaskActions): MenuItem[] {
  const open = (view: string) => () => navigate(attemptPath(t.id, a.number, view));
  const items: MenuItem[] = [{ label: "Output", onSelect: open("output") }];
  if (t.check) {
    items.push({ label: "Output of the check", onSelect: open("check") });
  }
  if (a.sandbox_id) {
    items.push({ label: "Open the sandbox", onSelect: () => navigate(pathFor("/sandboxes/:id", { id: a.sandbox_id ?? "" })) });
  }
  if (!isEnd(a)) {
    items.push({ label: "Stop", danger: true, disabled: actions.busy, onSelect: () => actions.stop(t, a) });
  }
  return items;
}

/** ResultNotes shows the error of an attempt and the warnings of its result. */
export function ResultNotes({ attempt: a, named = false }: { attempt: api.TaskAttempt; named?: boolean }) {
  const title = named ? `Attempt ${a.number}: ` : "";
  const failed = String(a.state) === "failed";
  return (
    <>
      {a.error ? (
        <div className={`note ${failed ? "error" : "warn"}`} data-testid="attempt-error">
          <div>
            <p>
              <strong>{title}</strong>
              <Untrusted value={a.error} max={Limits.message} />
            </p>
            {a.hint ? (
              <p className="hint">
                <Untrusted value={a.hint} max={Limits.message} />
              </p>
            ) : null}
          </div>
        </div>
      ) : null}
      {a.check?.error ? (
        <div className="note warn" data-testid="check-error">
          <p>
            <strong>{title}</strong>
            the check did not end. <Untrusted value={a.check.error} max={Limits.message} />
          </p>
        </div>
      ) : null}
      {(a.result?.work.warnings ?? []).slice(0, 20).map((w, i) => (
        <div key={i} className="note warn" data-testid="attempt-warning">
          <p>
            <strong>{title}</strong>
            <Untrusted value={w} max={Limits.message} />
          </p>
        </div>
      ))}
    </>
  );
}

/** Changes shows the number of files and lines of a result. */
export function Changes({ result: r }: { result: api.TaskResult }) {
  if (r.files === 0) {
    return <span className="muted">No changes</span>;
  }
  return (
    <span className="task-changes">
      {plural(r.files, "file", "files")} <span className="add-count">+{r.lines_added}</span> <span className="del-count">-{r.lines_deleted}</span>
    </span>
  );
}

export function TaskPage({ id }: { id: string }) {
  const { task: t, tokens, at, error, gone, offline, reload } = useTask(id);
  const actions = useTaskActions(reload, () => navigate("/tasks"));
  const badge = t ? taskBadge(t) : null;
  const attempts = t?.attempts ?? [];
  const known = attempts.some((a) => tokens.has(a.sandbox_id ?? ""));
  return (
    <Page
      title={t ? cleanText(t.name, 64) : "Task"}
      crumbs={taskCrumbs}
      mark={badge ? <span className={`badge ${badge.style}`}>{badge.text}</span> : null}
      testId="screen-task"
      subtitle={t ? `${plural(attempts.length, "attempt", "attempts")}, started ${formatTime(t.created_at)}` : gone || error ? "" : offline ? "The daemon does not run." : "Loading the task…"}
      actions={
        t ? (
          <>
            {t.active ? (
              <button type="button" className="btn" onClick={() => actions.stop(t)} disabled={offline || actions.busy}>
                Stop all
              </button>
            ) : null}
            <button type="button" className="btn" onClick={() => actions.again(t)} disabled={offline}>
              Run again…
            </button>
            <button type="button" className="btn danger" onClick={() => actions.remove(t)} disabled={offline || actions.busy}>
              Remove…
            </button>
          </>
        ) : null
      }
    >
      {error && !offline ? <TasksError error={error} title="Cannot load the task" /> : null}
      {gone ? <TaskGone /> : null}
      {t ? (
        <>
          <p className="task-text" data-testid="task-prompt">
            <Untrusted value={t.prompt} max={4000} multiline />
          </p>
          <dl className="details" data-testid="task-facts">
            <dt>Folder</dt>
            <dd>
              <Untrusted value={folderOf(t)} max={Limits.path} className="mono wrap-any" /> at the commit <span className="mono">{cleanText(t.base, 64).slice(0, 10)}</span>
              {String(t.mode) === "review" ? ", with the files that were in no commit" : ""}
            </dd>
            {t.check ? (
              <>
                <dt>Check</dt>
                <dd>
                  <Untrusted value={t.check} max={500} className="mono wrap-any" />
                </dd>
              </>
            ) : null}
            {t.timeout_s ? (
              <>
                <dt>Time limit</dt>
                <dd>{formatSpan(t.timeout_s * 1000)}</dd>
              </>
            ) : null}
          </dl>
          <div className="table-wrap">
            <table className="table" data-low="6" data-mid="4" data-testid="attempts-table">
              <thead>
                <tr>
                  <th scope="col">Attempt</th>
                  <th scope="col">State</th>
                  <th scope="col">Check</th>
                  <th scope="col">Time</th>
                  <th scope="col">Changes</th>
                  <th scope="col" className="num">
                    {known ? "Tokens" : <span className="sr-only">Tokens</span>}
                  </th>
                  <th scope="col" className="num actions-cell">
                    <span className="muted">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {attempts.map((a) => {
                  const st = stateBadge(a.state);
                  const check = checkBadge(a.check);
                  return (
                    <tr key={a.number} data-testid="attempt-row" data-number={a.number}>
                      <td>
                        <a className="task-name" href={href(attemptPath(t.id, a.number, a.result ? "changes" : "output"))}>
                          {a.number}. {cleanText(a.agent, 64)}
                        </a>
                        <span className="sub cell-wrap">
                          {a.branch ? (
                            <>
                              Branch <Untrusted value={a.branch} max={120} className="mono" />
                            </>
                          ) : (
                            <Untrusted value={a.sandbox} max={64} />
                          )}
                        </span>
                      </td>
                      <td>
                        <span className={`badge ${st.style}`}>{st.text}</span>
                      </td>
                      <td>{check ? <span className={`badge ${check.style}`}>{check.text}</span> : <span className="muted">-</span>}</td>
                      <td className="task-time">{agentTime(a, at) || <span className="muted">-</span>}</td>
                      <td>
                        {a.result ? (
                          <>
                            <Changes result={a.result} />
                            <span className="sub task-commits">{plural(a.result.work.commit_count, "commit", "commits")}</span>
                          </>
                        ) : (
                          <span className="muted">-</span>
                        )}
                      </td>
                      <td className="num">{tokens.has(a.sandbox_id ?? "") ? formatTokens(tokens.get(a.sandbox_id ?? "")) : known ? <span className="muted">-</span> : null}</td>
                      <td className="actions-cell">
                        <div className="actions">
                          <a className="btn small" href={href(attemptPath(t.id, a.number, a.result ? "changes" : "output"))} aria-label={`${a.result ? "Changes" : "Output"} of attempt ${a.number}`}>
                            {a.result ? "Changes" : "Output"}
                          </a>
                          <Menu label="Pick" ariaLabel={`Pick attempt ${a.number}`} items={pickItems(t, a, actions)} disabled={offline || !a.result} />
                          <Menu label="More" ariaLabel={`More actions for attempt ${a.number}`} items={moreItems(t, a, actions)} disabled={offline} />
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
          {attempts.map((a) => (
            <ResultNotes key={a.number} attempt={a} named />
          ))}
          <p className="hint muted task-hint">
            {t.check ? "A check that passes does not tell that the changes are correct: an agent can change the tests. " : ""}
            Read the changes before you use them.
          </p>
        </>
      ) : null}
      {actions.dialogs}
    </Page>
  );
}

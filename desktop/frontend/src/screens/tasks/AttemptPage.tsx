// The page of an attempt (/tasks/:id/:attempt/:view): its changes, its
// output, and the output of its check. The changes can also be the
// difference to the result of another attempt.

import { useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Menu } from "../../components/Menu.tsx";
import { Page } from "../../components/Page.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { useCall } from "../../lib/call.ts";
import { href, navigate } from "../../lib/router.ts";
import { type api, TaskService } from "../../lib/services.ts";
import { cleanText } from "../../lib/text.ts";
import type { View } from "../sandbox/FileDiff.tsx";
import { agentTime, checkBadge, isEnd, stateBadge } from "./model.ts";
import { OutputView } from "./OutputView.tsx";
import { PatchView } from "./PatchView.tsx";
import { attemptPath, Changes, pickItems, ResultNotes, TaskGone, TasksError } from "./TaskPage.tsx";
import { taskPath, useTask, useTaskActions } from "./useTasks.tsx";

export function AttemptPage({ id, number, view }: { id: string; number: number; view: string }) {
  const { task: t, at, error, gone, offline, reload } = useTask(id);
  const actions = useTaskActions(reload, () => navigate("/tasks"));
  const a = t?.attempts?.find((x) => x.number === number) ?? null;
  const name = t ? cleanText(t.name, 64) : "Task";
  const st = a ? stateBadge(a.state) : null;
  const check = checkBadge(a?.check);
  const tabs = [
    { view: "changes", label: "Changes" },
    { view: "output", label: "Output" },
    ...(t?.check ? [{ view: "check", label: "Output of the check" }] : []),
  ];
  return (
    <Page
      title={`Attempt ${Number.isInteger(number) ? number : ""}`.trim()}
      crumbs={[
        { label: "Tasks", path: "/tasks" },
        { label: name, path: taskPath({ id }) },
      ]}
      mark={st ? <span className={`badge ${st.style}`}>{st.text}</span> : null}
      testId="screen-attempt"
      subtitle={
        t && a ? (
          <span data-testid="attempt-about">
            <Untrusted value={a.agent} max={64} />
            {agentTime(a, at) ? ` · ${agentTime(a, at)}` : ""}
            {a.result ? (
              <>
                {" "}
                · <Changes result={a.result} />
              </>
            ) : null}
            {check ? (
              <>
                {" "}
                · check <span className={`badge ${check.style}`}>{check.text}</span>
              </>
            ) : null}
          </span>
        ) : t || gone || error ? (
          ""
        ) : offline ? (
          "The daemon does not run."
        ) : (
          "Loading the attempt…"
        )
      }
      actions={
        t && a ? (
          <>
            {(t.attempts?.length ?? 0) > 1 ? (
              <select className="input task-go" aria-label="Go to another attempt" value={number} onChange={(e) => navigate(attemptPath(t.id, Number(e.target.value), view))}>
                {(t.attempts ?? []).map((x) => (
                  <option key={x.number} value={x.number}>
                    {x.number}. {cleanText(x.agent, 64)}
                  </option>
                ))}
              </select>
            ) : null}
            {isEnd(a) ? null : (
              <button type="button" className="btn" onClick={() => actions.stop(t, a)} disabled={offline || actions.busy}>
                Stop
              </button>
            )}
            <Menu label="Pick" ariaLabel={`Pick attempt ${a.number}`} items={pickItems(t, a, actions)} disabled={offline || !a.result} large />
          </>
        ) : null
      }
    >
      {error && !offline ? <TasksError error={error} title="Cannot load the task" /> : null}
      {gone ? <TaskGone /> : null}
      {t && !a ? (
        <div className="note info" role="status">
          <p>
            The task has no attempt with this number. Go back to <a href={href(taskPath(t))}>{name}</a>.
          </p>
        </div>
      ) : null}
      {t && a ? (
        <>
          <nav className="tabs" aria-label="Views of the attempt">
            {tabs.map((x) => (
              <a key={x.view} className="tab" href={href(attemptPath(t.id, a.number, x.view))} aria-current={x.view === view ? "page" : undefined} data-testid={`tab-${x.view}`}>
                {x.label}
              </a>
            ))}
          </nav>
          <ResultNotes attempt={a} />
          {view === "output" || view === "check" ? (
            <OutputView key={`${a.number}/${view}`} task={t.id} attempt={a.number} check={view === "check"} live={!isEnd(a)} />
          ) : a.result ? (
            <AttemptChanges key={`${a.number}/${a.result.work.commit}`} task={t} attempt={a} />
          ) : (
            <div className="empty" data-testid="no-result">
              <p>
                <strong>No changes yet.</strong>
              </p>
              <p>{isEnd(a) ? "The attempt ended with no result." : "Sandpit saves the changes when the agent ends."}</p>
            </div>
          )}
        </>
      ) : null}
      {actions.dialogs}
    </Page>
  );
}

function AttemptChanges({ task, attempt: a }: { task: api.Task; attempt: api.TaskAttempt }) {
  const others = (task.attempts ?? []).filter((x) => x.number !== a.number && x.result);
  const [to, setTo] = useState(0);
  const [view, setView] = useState<View>("unified");
  return (
    <>
      <div className="tab-toolbar">
        {others.length > 0 ? (
          <label className="task-compare">
            Show the changes from
            <select className="input" value={to} onChange={(e) => setTo(Number(e.target.value))} data-testid="compare">
              <option value={0}>the start to this attempt</option>
              {others.map((x) => (
                <option key={x.number} value={x.number}>
                  this attempt to {x.number}. {cleanText(x.agent, 64)}
                </option>
              ))}
            </select>
          </label>
        ) : null}
        <span className="grow" />
        <div className="segments" role="group" aria-label="View">
          {(["unified", "split"] as const).map((v) => (
            <button key={v} type="button" aria-pressed={view === v} onClick={() => setView(v)}>
              {v === "unified" ? "Unified" : "Split"}
            </button>
          ))}
        </div>
      </div>
      {/* The key drops the last changes at once, so that they do not show with the name of the other attempt. */}
      <AttemptPatch key={to} task={task} number={a.number} to={to} view={view} />
    </>
  );
}

function AttemptPatch({ task, number, to, view }: { task: api.Task; number: number; to: number; view: View }) {
  const { data, error } = useCall(() => TaskService.Diff(task.id, number, to), [task.id, number, to]);
  return (
    <>
      <ErrorNote error={error} title="Cannot load the changes" />
      {data ? (
        <PatchView
          patch={data}
          view={view}
          empty={to ? "The two attempts have the same files." : "The agent changed no file."}
          command={`sandpit task diff ${cleanText(task.name, 64)} ${number}${to ? ` ${to}` : ""}`}
        />
      ) : error ? null : (
        <p className="muted" role="status">
          Loading the changes…
        </p>
      )}
    </>
  );
}

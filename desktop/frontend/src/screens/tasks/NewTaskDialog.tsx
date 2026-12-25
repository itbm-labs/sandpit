// The dialog "New task": the folder, the work, the agents, the number of
// attempts, the check and the time limit. "More options" has the values
// that most tasks do not need. The daemon checks each value again.

import { type FormEvent, useEffect, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Field } from "../../components/Field.tsx";
import { Modal } from "../../components/Modal.tsx";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { plural } from "../../lib/format.ts";
import { type api, TaskService } from "../../lib/services.ts";
import { useAgentOptions, useAgentTemplates } from "../sandboxes/AgentPicker.tsx";
import { findAgent } from "../sandboxes/agents.ts";
import { useComputer, useFolder } from "../sandboxes/folder.ts";
import { FolderField } from "../sandboxes/FolderField.tsx";
import { agentReadiness } from "../sandboxes/model.ts";
import { SignIn } from "../sandboxes/SignIn.tsx";
import { type CheckedTask, checkTask, inMore, MaxAttempts, newTaskForm, type TaskField, taskFields, type TaskForm, Times, usesMore } from "./model.ts";

export interface NewTaskDialogProps {
  /** from is a task whose values the dialog starts with, or null. */
  from: api.Task | null;
  onClose: () => void;
  onCreated: (t: api.Task) => void;
}

const modes = [
  { value: "clone", label: "Clone", help: "Each attempt gets a clone of the last commit. Files that are in no commit are not in it." },
  { value: "review", label: "Review", help: "Each attempt gets the folder as it is now, also the files that are in no commit. Do not work in the folder until the task ends." },
] as const;

export function NewTaskDialog({ from, onClose, onCreated }: NewTaskDialogProps) {
  const facts = useComputer();
  const agents = useAgentOptions();
  const templates = useAgentTemplates();
  const [form, setForm] = useState<TaskForm>(() => newTaskForm(from));
  const [left, setLeft] = useState<ReadonlySet<string>>(new Set());
  const [tried, setTried] = useState(false);
  const [more, setMore] = useState(() => usesMore(form));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<AppError | null>(null);
  const [focus, setFocus] = useState<{ field: TaskField } | null>(null);
  const errorBox = useRef<HTMLDivElement>(null);
  const folder = useFolder(form.folder, facts);
  const change = (c: Partial<TaskForm>) => setForm((f) => ({ ...f, ...c }));
  // An agent with no command for a prompt, such as the shell, cannot do a task.
  const all = [...agents.builtin, ...agents.own].filter((a) => a.name !== "shell" && !a.problem);
  const chosen = form.agents.filter((n) => all.some((a) => a.name === n));
  const checked = checkTask({ ...form, agents: chosen }, facts);

  // A field shows its problem after the user leaves it, or after Start.
  const shown: CheckedTask["problems"] = {};
  for (const f of taskFields) {
    const p = checked.problems[f] ?? (tried ? checked.missing[f] : undefined);
    if (p && (tried || left.has(`nt-${f}`) || f === "count")) {
      shown[f] = p;
    }
  }

  useEffect(() => {
    if (focus) {
      document.getElementById(`nt-${focus.field}`)?.focus();
    }
  }, [focus]);
  useEffect(() => {
    if (error) {
      errorBox.current?.scrollIntoView?.({ block: "nearest" });
    }
  }, [error]);

  const submit = async (e: FormEvent) => {
    // React also gives the form the submit of a dialog that this one opens.
    if (e.target !== e.currentTarget) {
      return;
    }
    e.preventDefault();
    if (busy) {
      return;
    }
    const bad = taskFields.find((f) => checked.problems[f] ?? checked.missing[f]);
    if (bad) {
      setTried(true);
      if (inMore(bad)) {
        setMore(true);
      }
      setFocus({ field: bad });
      return;
    }
    setBusy(true);
    setError(null);
    const r = await attempt(TaskService.Create(checked.request));
    setBusy(false);
    if (r.value) {
      onCreated(r.value);
    } else {
      setError(r.error ?? null);
    }
  };
  const text = (key: "check" | "name" | "parallel" | "cpus" | "memory" | "count") => ({
    className: key === "check" ? "input mono" : "input",
    value: form[key],
    onChange: (e: { target: { value: string } }) => change({ [key]: e.target.value }),
    autoComplete: "off",
    autoCapitalize: "off",
    spellCheck: false,
  });
  return (
    <Modal
      title="New task"
      onClose={onClose}
      testId="new-task"
      className="new-sandbox"
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" form="new-task-form" className="btn primary" disabled={busy}>
            {busy ? "Starting…" : checked.total > 0 ? `Start ${plural(checked.total, "attempt", "attempts")}` : "Start"}
          </button>
        </>
      }
    >
      <form
        id="new-task-form"
        className="form"
        noValidate
        onSubmit={(e) => void submit(e)}
        onBlur={(e) => {
          const id = e.target.closest<HTMLElement>("[data-field]")?.dataset.field;
          if (id && e.relatedTarget) {
            setLeft((l) => (l.has(id) ? l : new Set(l).add(id)));
          }
        }}
      >
        <FolderField id="nt-folder" value={form.folder} onChange={(v) => change({ folder: v })} onError={setError} mode="task" problem={shown.folder} folder={folder} />
        <Field
          id="nt-prompt"
          label="Work for the agents"
          problem={shown.prompt}
          help="Each attempt gets this text in a sandbox of its own. The agent cannot ask you a question, so tell it what to do when something is not clear."
        >
          {(c) => (
            <textarea
              {...c}
              className="input"
              rows={4}
              value={form.prompt}
              onChange={(e) => change({ prompt: e.target.value })}
              placeholder="The login test fails when the password has a space. Find the cause, fix it, and add a test."
              data-autofocus={from ? true : undefined}
            />
          )}
        </Field>
        <fieldset className="agents" data-testid="task-agents" aria-describedby={shown.agents ? "nt-agents-problem" : undefined}>
          <legend>Agents</legend>
          <div className="agent-cards">
            {all.map((a, i) => {
              const r = agentReadiness(templates, a.name);
              return (
                <label key={a.name} className="agent-card" data-testid={`agent-${a.name}`}>
                  <input
                    id={i === 0 ? "nt-agents" : undefined}
                    type="checkbox"
                    checked={chosen.includes(a.name)}
                    onChange={(e) => change({ agents: all.map((x) => x.name).filter((n) => (n === a.name ? e.target.checked : chosen.includes(n))) })}
                  />
                  <span className="agent-text">
                    <span className="agent-name">{a.label}</span>
                    <span className="agent-line">
                      <span className="muted agent-about">{a.about}</span>
                      {r ? <span className={`badge ${r.style}`}>{r.badge}</span> : null}
                    </span>
                  </span>
                </label>
              );
            })}
          </div>
          {shown.agents ? (
            <p className="field-error" id="nt-agents-problem">
              {shown.agents}
            </p>
          ) : null}
        </fieldset>
        {chosen.length === 1 ? <SignIn key={chosen[0]} agent={chosen[0]} compact testId="nt" /> : null}
        {chosen.length > 1 ? (
          <ul className="task-signin" aria-label="Sign-in of the agents">
            {chosen.map((n) => (
              <li key={n}>
                <span className="muted">{findAgent(agents, n)?.label ?? n}</span>
                <SignIn agent={n} compact testId={`nt-${n}`} />
              </li>
            ))}
          </ul>
        ) : null}
        <div className="form-cols">
          <Field id="nt-count" label="Attempts for each agent" problem={shown.count} help={checked.total > 0 ? `${plural(checked.total, "attempt", "attempts")} in total.` : undefined}>
            {(c) => <input {...c} {...text("count")} type="number" min={1} max={MaxAttempts} />}
          </Field>
          <Field id="nt-timeout" label="Time limit" help="For the agent, and also for the check.">
            {(c) => (
              <select {...c} className="input" value={form.timeout} onChange={(e) => change({ timeout: Number(e.target.value) })}>
                {Times.some((t) => t.value === form.timeout) ? null : <option value={form.timeout}>{Math.round(form.timeout / 60)} minutes</option>}
                {Times.map((t) => (
                  <option key={t.value} value={t.value}>
                    {t.label}
                  </option>
                ))}
              </select>
            )}
          </Field>
        </div>
        <Field id="nt-check" label="Check command (optional)" problem={shown.check} help="Runs in each sandbox after its agent, for example the tests. The comparison shows if it passed.">
          {(c) => <input {...c} {...text("check")} placeholder="npm ci && npm test" />}
        </Field>
        <details className="fold" open={more} onToggle={(e) => setMore(e.currentTarget.open)} data-testid="task-more">
          <summary>More options</summary>
          <div className="fold-body">
            <Field id="nt-mode" label="Mode" help={modes.find((m) => m.value === form.mode)?.help}>
              {(c) => (
                <select {...c} className="input" value={form.mode} onChange={(e) => change({ mode: e.target.value })}>
                  {modes.map((m) => (
                    <option key={m.value} value={m.value}>
                      {m.label}
                    </option>
                  ))}
                </select>
              )}
            </Field>
            <Field id="nt-name" label="Name" problem={shown.name} help="The sandboxes get this name and a number. Leave the field empty to use the first words of the text.">
              {(c) => <input {...c} {...text("name")} maxLength={40} placeholder="fix-login" />}
            </Field>
            <div className="form-cols">
              <Field id="nt-parallel" label="At the same time" problem={shown.parallel}>
                {(c) => <input {...c} {...text("parallel")} inputMode="numeric" placeholder="Default" />}
              </Field>
              <Field id="nt-cpus" label="CPUs" problem={shown.cpus}>
                {(c) => <input {...c} {...text("cpus")} inputMode="numeric" placeholder="Default" />}
              </Field>
              <Field id="nt-memory" label="Memory" problem={shown.memory}>
                {(c) => <input {...c} {...text("memory")} placeholder="Default" />}
              </Field>
            </div>
            <label className="check">
              <input type="checkbox" checked={form.keepRunning} onChange={(e) => change({ keepRunning: e.target.checked })} />
              Do not stop the sandboxes after the end
            </label>
          </div>
        </details>
        <div ref={errorBox}>
          <ErrorNote error={error} title="Cannot start the task" />
        </div>
      </form>
    </Modal>
  );
}

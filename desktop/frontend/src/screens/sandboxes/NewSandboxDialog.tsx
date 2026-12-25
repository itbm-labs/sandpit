// The "New sandbox" dialog. The simple form asks for the agent, the mode,
// the workspace folder, a name, the base template, the backend and the
// display. The Advanced section has the other options of "sandpit create"
// (Advanced.tsx), and the last part shows the command of the CLI that does
// the same.
//
// Create starts a job that makes the sandbox (JobService.CreateSandbox). The
// daemon checks every value before the job starts, so the dialog shows a
// mistake and keeps the values. The job then shows its own progress.

import { type FormEvent, useCallback, useEffect, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Field } from "../../components/Field.tsx";
import { Modal } from "../../components/Modal.tsx";
import { attempt, useCall } from "../../lib/call.ts";
import { DisplaySizes } from "../../lib/display.ts";
import { type AppError, Codes } from "../../lib/errors.ts";
import { type JobItem, putJob } from "../../lib/jobs.ts";
import { type api, JobService, type NetworkAccess, SandboxService, SystemService } from "../../lib/services.ts";
import { cleanText } from "../../lib/text.ts";
import { Advanced } from "./Advanced.tsx";
import { AgentPicker, useAgentOptions, useAgentTemplates } from "./AgentPicker.tsx";
import { findAgent } from "./agents.ts";
import { BaseTemplate } from "./BaseTemplate.tsx";
import { commandsOf } from "./command.ts";
import { CommandFold } from "./CommandFold.tsx";
import { appliesTo, checkForm, type Field as FieldName, fieldOrder, type Form, isAdvanced, newForm, type Problems } from "./create.ts";
import { useComputer, useFolder } from "./folder.ts";
import { FolderField } from "./FolderField.tsx";
import { defaultName, hostFolder, Modes } from "./model.ts";
import { SignIn } from "./SignIn.tsx";

export interface NewSandboxDialogProps {
  onClose: () => void;
  /** onCreated gets the job that makes the sandbox. */
  onCreated: (job: JobItem) => void;
}

/** MaxName is the longest sandbox name on the screen. */
export const MaxName = 64;

/** createSandbox starts a job that makes a sandbox. It returns the job or the error of the request. */
export async function createSandbox(req: api.SandboxCreate, network: NetworkAccess = "" as NetworkAccess): Promise<{ job?: JobItem; error?: AppError }> {
  const r = await attempt(JobService.CreateSandbox(req, network));
  if (r.error) {
    return { error: r.error };
  }
  const job = putJob(r.value);
  return job ? { job } : { error: { code: Codes.internal, message: "The app did not start the job.", hint: "Try again." } };
}

/**
 * nameNote tells about a sandbox that the daemon has already: with the name,
 * or for the same agent, folder and mode. path is the absolute path of the
 * folder, for example for "~/project", or "" when the app does not know it.
 */
export function nameNote(form: Form, sandboxes: readonly api.Sandbox[], path = ""): string {
  const name = form.name.trim();
  if (name !== "") {
    return sandboxes.some((s) => s.name === name) ? "A sandbox has this name already. Use another name." : "";
  }
  const folder = (path || form.workspace.trim()).replace(/(.)\/+$/, "$1");
  if (form.mode === "mountless" || form.worktree.trim() !== "" || folder === "") {
    return "";
  }
  const same = sandboxes.find((s) => s.agent === form.agent && s.mode === form.mode && hostFolder(s) === folder);
  return same ? `The sandbox ${cleanText(same.name, MaxName)} has this agent, folder and mode. Create opens it. To make another sandbox, type a name.` : "";
}

/** nameHelp is the help of the field for the name. name is the default name, or "" while the app does not know it. */
export function nameHelp(name: string, sandboxes: readonly api.Sandbox[]): string {
  const help = "Leave the name empty to use the default name.";
  return name !== "" && sandboxes.some((s) => s.name === name) ? `${help} Another sandbox has the name ${name}, so Sandpit adds a suffix to it.` : help;
}

/**
 * useLeft returns the fields that the user left, and a function that adds
 * one. A field shows its problem after the user leaves it. The text of the
 * problem moves the fields below it, so it waits until the mouse button is
 * up: a click that leaves the field would miss its target.
 */
function useLeft(): [ReadonlySet<string>, (id: string) => void] {
  const [left, setLeft] = useState<ReadonlySet<string>>(new Set());
  const pressed = useRef(false);
  const waiting = useRef<string[]>([]);
  useEffect(() => {
    const down = () => {
      pressed.current = true;
    };
    const up = () => {
      pressed.current = false;
      const ids = waiting.current.splice(0);
      if (ids.length > 0) {
        // The click comes after this event.
        setTimeout(() => setLeft((l) => new Set([...l, ...ids])));
      }
    };
    document.addEventListener("pointerdown", down, true);
    document.addEventListener("pointerup", up, true);
    document.addEventListener("pointercancel", up, true);
    return () => {
      document.removeEventListener("pointerdown", down, true);
      document.removeEventListener("pointerup", up, true);
      document.removeEventListener("pointercancel", up, true);
    };
  }, []);
  const leave = useCallback((id: string) => {
    if (pressed.current) {
      waiting.current.push(id);
    } else {
      setLeft((l) => (l.has(id) ? l : new Set(l).add(id)));
    }
  }, []);
  return [left, leave];
}

export function NewSandboxDialog({ onClose, onCreated }: NewSandboxDialogProps) {
  const templates = useAgentTemplates();
  const agents = useAgentOptions();
  const facts = useComputer();
  const { data: info } = useCall(() => SystemService.Info(), []);
  const { data: rows } = useCall(() => SandboxService.List(), []);
  const [form, setForm] = useState<Form>(newForm);
  const [error, setError] = useState<AppError | null>(null);
  const [saving, setSaving] = useState(false);
  const [advanced, setAdvanced] = useState(false);
  // A field shows its problem after the user leaves it, or after Create.
  const [left, leave] = useLeft();
  const [tried, setTried] = useState(false);
  // focus is the field that gets the focus after a Create with a mistake.
  const [focus, setFocus] = useState<{ field: FieldName } | null>(null);
  const errorBox = useRef<HTMLDivElement>(null);

  const change = (c: Partial<Form>) => setForm((f) => ({ ...f, ...c }));
  // The daemon refuses an agent file that is not valid. The picker tells why.
  const badAgent = !!findAgent(agents, form.agent)?.problem;
  const checked = checkForm(form, facts);
  const visible: Problems = {};
  for (const f of fieldOrder) {
    const p = checked.problems[f] ?? (tried ? checked.missing[f] : undefined);
    if (p && (tried || left.has(`ns-${f}`))) {
      visible[f] = p;
    }
  }
  const needsFolder = appliesTo(form.mode).folder;
  const folder = useFolder(needsFolder ? form.workspace : "", facts);
  const sandboxes = (rows ?? []).map((r) => r.sandbox);
  // The default name comes from the folder, so there is none before it.
  const workspace = needsFolder ? folder?.path || form.workspace.trim() : "";
  const byDefault = needsFolder && workspace === "" ? "" : defaultName(form.agent, workspace);
  const sameSandbox = nameNote(form, sandboxes, folder?.path);
  const backends = (info?.backends ?? []).filter((b) => b.available);

  useEffect(() => {
    if (focus) {
      document.getElementById(`ns-${focus.field}`)?.focus();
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
    if (saving || badAgent) {
      return;
    }
    const bad = fieldOrder.find((f) => checked.problems[f] ?? checked.missing[f]);
    if (bad) {
      setTried(true);
      if (isAdvanced(bad)) {
        setAdvanced(true);
      }
      setFocus({ field: bad });
      return;
    }
    setSaving(true);
    setError(null);
    const r = await createSandbox(checked.request, checked.network);
    setSaving(false);
    if (r.job) {
      onCreated(r.job);
    } else {
      setError(r.error ?? null);
    }
  };

  const valid = Object.keys(checked.problems).length === 0;
  const commands = !valid
    ? { lines: [], problem: "Correct the marked fields to see the command." }
    : Object.keys(checked.missing).length > 0
      ? { lines: [], problem: "Select a workspace folder to see the command." }
      : commandsOf({ request: checked.request, network: checked.network, host: facts.host, windows: facts.windows, taken: sandboxes.map((s) => s.name) });
  return (
    <Modal
      title="New sandbox"
      onClose={onClose}
      testId="new-sandbox"
      className="new-sandbox"
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" form="new-sandbox-form" className="btn primary" disabled={saving || badAgent}>
            {saving ? "Checking…" : "Create"}
          </button>
        </>
      }
    >
      <form
        id="new-sandbox-form"
        className="form"
        noValidate
        onSubmit={(e) => void submit(e)}
        onBlur={(e) => {
          const id = e.target.closest<HTMLElement>("[data-field]")?.dataset.field;
          if (id) {
            leave(id);
          }
        }}
      >
        <div>
          <AgentPicker value={form.agent} onChange={(agent) => change({ agent })} options={agents} templates={templates} autoFocus />
          <SignIn key={form.agent} agent={form.agent} compact testId="ns" />
        </div>
        <Field id="ns-mode" label="Mode" help={Modes.find((m) => m.mode === form.mode)?.help}>
          {(control) => (
            <select {...control} className="input" value={form.mode} onChange={(e) => change({ mode: e.target.value })}>
              {Modes.map((m) => (
                <option key={m.mode} value={m.mode}>
                  {m.label}
                </option>
              ))}
            </select>
          )}
        </Field>
        {needsFolder ? (
          <FolderField
            id="ns-workspace"
            value={form.workspace}
            onChange={(workspace) => change({ workspace })}
            onError={setError}
            mode={form.mode}
            worktree={form.worktree.trim() !== "" && appliesTo(form.mode).worktree}
            problem={visible.workspace}
            folder={folder}
          />
        ) : null}
        <Field
          id="ns-name"
          label="Name"
          problem={visible.name}
          warning={sameSandbox || undefined}
          help={form.name.trim() === "" && sameSandbox === "" ? nameHelp(byDefault, sandboxes) : nameHelp("", [])}
        >
          {(control) => (
            <input
              {...control}
              className="input"
              value={form.name}
              onChange={(e) => change({ name: e.target.value })}
              placeholder={byDefault}
              autoComplete="off"
              autoCapitalize="off"
              spellCheck={false}
            />
          )}
        </Field>
        <BaseTemplate value={form.base} onChange={(base) => change({ base })} problem={visible.base} />
        <div className="form-cols">
          <Field id="ns-backend" label="Backend">
            {(control) => (
              <select {...control} className="input" value={form.backend} onChange={(e) => change({ backend: e.target.value })}>
                <option value="">Default (from the settings)</option>
                {backends.map((b) => (
                  <option key={b.name} value={b.name}>
                    {cleanText(b.name, 32)}
                  </option>
                ))}
              </select>
            )}
          </Field>
          <Field id="ns-display" label="Display" help="A virtual screen for desktop programs, in the Display tab. You cannot add or change it later.">
            {(control) => (
              <select {...control} className="input" value={form.display} onChange={(e) => change({ display: e.target.value })}>
                <option value="">No display</option>
                {DisplaySizes.map((d) => (
                  <option key={`${d.width}x${d.height}`} value={`${d.width}x${d.height}`}>
                    {d.label}
                  </option>
                ))}
              </select>
            )}
          </Field>
        </div>
        <label className="check">
          <input type="checkbox" checked={form.start} onChange={(e) => change({ start: e.target.checked })} />
          Start the sandbox now
        </label>
        <Advanced form={form} onChange={change} problems={visible} info={info} open={advanced} onToggle={setAdvanced} onError={setError} />
        <CommandFold commands={commands} />
        <div ref={errorBox}>
          <ErrorNote error={error} title="Cannot create the sandbox" />
        </div>
      </form>
    </Modal>
  );
}

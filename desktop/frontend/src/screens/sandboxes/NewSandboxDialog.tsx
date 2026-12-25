// The "New sandbox" dialog. It asks for the agent, the workspace folder,
// the mode, a name, the backend and the display, and starts a job that
// makes the sandbox (JobService.CreateSandbox). The daemon checks every
// value before the job starts, so the dialog shows a mistake and keeps the
// values. The job then shows its own progress.

import { type FormEvent, useEffect, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Modal } from "../../components/Modal.tsx";
import { attempt } from "../../lib/call.ts";
import { DisplaySizes, parseSize } from "../../lib/display.ts";
import { type AppError, Codes } from "../../lib/errors.ts";
import { type JobItem, putJob } from "../../lib/jobs.ts";
import { type api, JobService, SystemService } from "../../lib/services.ts";
import { cleanText, hasUnsafe } from "../../lib/text.ts";
import { AgentPicker, useAgentTemplates } from "./AgentPicker.tsx";
import { FolderField } from "./FolderField.tsx";
import { defaultName, Modes } from "./model.ts";

export interface NewSandboxDialogProps {
  onClose: () => void;
  /** onCreated gets the job that makes the sandbox. */
  onCreated: (job: JobItem) => void;
}

/** MaxName is the longest sandbox name that the dialog takes. */
export const MaxName = 64;

/** createSandbox starts a job that makes a sandbox. It returns the job or the error of the request. */
export async function createSandbox(req: api.SandboxCreate): Promise<{ job?: JobItem; error?: AppError }> {
  const r = await attempt(JobService.CreateSandbox(req));
  if (r.error) {
    return { error: r.error };
  }
  const job = putJob(r.value);
  return job ? { job } : { error: { code: Codes.internal, message: "The app did not start the job.", hint: "Try again." } };
}

export function NewSandboxDialog({ onClose, onCreated }: NewSandboxDialogProps) {
  const templates = useAgentTemplates();
  const [agent, setAgent] = useState("claude");
  const [workspace, setWorkspace] = useState("");
  const [mode, setMode] = useState("direct");
  const [name, setName] = useState("");
  const [backend, setBackend] = useState("");
  const [display, setDisplay] = useState("");
  const [start, setStart] = useState(true);
  const [backends, setBackends] = useState<api.BackendInfo[]>([]);
  const [error, setError] = useState<AppError | null>(null);
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    let live = true;
    const p = SystemService.Info();
    p.then(
      (info) => {
        if (live) {
          setBackends((info?.backends ?? []).filter((b) => b.available));
        }
      },
      () => undefined,
    );
    return () => {
      live = false;
      p.cancel();
    };
  }, []);

  const needsFolder = mode !== "mountless";
  const problem = (() => {
    if (needsFolder && workspace.trim() === "") {
      return "Select the workspace folder.";
    }
    if (hasUnsafe(workspace) || hasUnsafe(name)) {
      return "Remove the control characters from the folder and the name.";
    }
    if (name.length > MaxName) {
      return `The name can have at most ${MaxName} characters.`;
    }
    return "";
  })();

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (problem || saving) {
      return;
    }
    setSaving(true);
    setError(null);
    const req: api.SandboxCreate = {
      agent,
      mode: mode as api.WorkspaceMode,
      start,
      workspace: needsFolder ? workspace.trim() : undefined,
      name: name.trim() || undefined,
      backend: backend || undefined,
      display: parseSize(display) ?? undefined,
    };
    const r = await createSandbox(req);
    setSaving(false);
    if (r.job) {
      onCreated(r.job);
    } else {
      setError(r.error ?? null);
    }
  };

  const modeHelp = Modes.find((m) => m.mode === mode)?.help ?? "";
  return (
    <Modal
      title="New sandbox"
      onClose={onClose}
      testId="new-sandbox"
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" form="new-sandbox-form" className="btn primary" disabled={!!problem || saving}>
            {saving ? "Checking…" : "Create"}
          </button>
        </>
      }
    >
      <form id="new-sandbox-form" onSubmit={(e) => void submit(e)} style={{ display: "flex", flexDirection: "column", gap: 12 }}>
        <AgentPicker value={agent} onChange={setAgent} templates={templates} autoFocus />
        <div className="field">
          <label htmlFor="ns-mode">Mode</label>
          <select id="ns-mode" className="input" value={mode} onChange={(e) => setMode(e.target.value)}>
            {Modes.map((m) => (
              <option key={m.mode} value={m.mode}>
                {m.label}
              </option>
            ))}
          </select>
          <span className="help">{modeHelp}</span>
        </div>
        {needsFolder ? (
          <FolderField id="ns-workspace" value={workspace} onChange={setWorkspace} onError={setError} />
        ) : null}
        <div className="field">
          <label htmlFor="ns-name">Name</label>
          <input
            id="ns-name"
            className="input"
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder={cleanText(defaultName(agent, needsFolder ? workspace : ""), MaxName)}
            autoComplete="off"
            spellCheck={false}
            maxLength={MaxName * 2}
          />
          <span className="help">Leave the name empty to use the default name.</span>
        </div>
        <div className="field">
          <label htmlFor="ns-backend">Backend</label>
          <select id="ns-backend" className="input" value={backend} onChange={(e) => setBackend(e.target.value)}>
            <option value="">Default (from the settings)</option>
            {backends.map((b) => (
              <option key={b.name} value={b.name}>
                {cleanText(b.name, 32)}
              </option>
            ))}
          </select>
        </div>
        <div className="field">
          <label htmlFor="ns-display">Display</label>
          <select id="ns-display" className="input" value={display} onChange={(e) => setDisplay(e.target.value)}>
            <option value="">No display</option>
            {DisplaySizes.map((d) => (
              <option key={`${d.width}x${d.height}`} value={`${d.width}x${d.height}`}>
                {d.label}
              </option>
            ))}
          </select>
          <span className="help">A virtual screen for desktop programs. You see it in the Display tab. You cannot add or change it later.</span>
        </div>
        <label className="row">
          <input type="checkbox" checked={start} onChange={(e) => setStart(e.target.checked)} />
          Start the sandbox after the create
        </label>
        {problem && (workspace !== "" || name !== "") ? <p className="muted">{problem}</p> : null}
        <ErrorNote error={error} title="Cannot create the sandbox" />
      </form>
    </Modal>
  );
}

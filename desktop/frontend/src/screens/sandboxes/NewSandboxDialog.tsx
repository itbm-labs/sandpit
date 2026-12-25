// The "New sandbox" dialog. It asks for the agent, the workspace folder,
// the mode, a name, the backend and the display, and creates the sandbox
// with SandboxService.Create. The daemon checks every value again.

import { type FormEvent, useEffect, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Modal } from "../../components/Modal.tsx";
import { attempt } from "../../lib/call.ts";
import { DisplaySizes, parseSize } from "../../lib/display.ts";
import type { AppError } from "../../lib/errors.ts";
import { type AgentChoice, type api, AppService, SandboxService, SystemService } from "../../lib/services.ts";
import { cleanText, hasUnsafe } from "../../lib/text.ts";
import { agentOptions } from "./agents.ts";
import { defaultName, Modes } from "./model.ts";

export interface NewSandboxDialogProps {
  onClose: () => void;
  /** onCreated gets the operation of the create and the name of the sandbox. */
  onCreated: (op: api.Operation, name: string) => void;
}

/** MaxName is the longest sandbox name that the dialog takes. */
export const MaxName = 64;

export function NewSandboxDialog({ onClose, onCreated }: NewSandboxDialogProps) {
  const [agent, setAgent] = useState("claude");
  const [workspace, setWorkspace] = useState("");
  const [mode, setMode] = useState("direct");
  const [name, setName] = useState("");
  const [backend, setBackend] = useState("");
  const [display, setDisplay] = useState("");
  const [start, setStart] = useState(true);
  const [backends, setBackends] = useState<api.BackendInfo[]>([]);
  const [daemonAgents, setDaemonAgents] = useState<AgentChoice[]>([]);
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
    // Without an answer, the list has the built-in agents.
    const q = SandboxService.Agents();
    q.then(
      (list) => {
        if (live) {
          setDaemonAgents(list ?? []);
        }
      },
      () => undefined,
    );
    return () => {
      live = false;
      p.cancel();
      q.cancel();
    };
  }, []);

  const agents = agentOptions(daemonAgents);
  const agentOption = [...agents.builtin, ...agents.own].find((a) => a.name === agent);
  const needsFolder = mode !== "mountless";
  const problem = (() => {
    if (agentOption?.problem) {
      return agentOption.problem;
    }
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

  const pick = async () => {
    const r = await attempt(AppService.PickFolder("Select the workspace folder"));
    if (r.error) {
      setError(r.error);
    } else if (r.value) {
      setWorkspace(r.value);
    }
  };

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
    const r = await attempt(SandboxService.Create(req));
    setSaving(false);
    if (r.error) {
      setError(r.error);
      return;
    }
    if (r.value) {
      onCreated(r.value, req.name ?? defaultName(agent, req.workspace ?? ""));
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
            {saving ? "Creating…" : "Create"}
          </button>
        </>
      }
    >
      <form id="new-sandbox-form" onSubmit={(e) => void submit(e)} style={{ display: "flex", flexDirection: "column", gap: 12 }}>
        <div className="field">
          <label htmlFor="ns-agent">Agent</label>
          <select id="ns-agent" className="input" value={agent} onChange={(e) => setAgent(e.target.value)} data-autofocus>
            {agents.builtin.map((a) => (
              <option key={a.name} value={a.name}>
                {a.label}
              </option>
            ))}
            {agents.own.length > 0 ? (
              <optgroup label="Your agents">
                {agents.own.map((a) => (
                  <option key={a.name} value={a.name}>
                    {a.label}
                  </option>
                ))}
              </optgroup>
            ) : null}
          </select>
          {agentOption?.help && !agentOption.problem ? (
            <span className="help" data-testid="agent-help">
              <bdi>{agentOption.help}</bdi>
            </span>
          ) : null}
        </div>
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
          <div className="field">
            <label htmlFor="ns-workspace">Workspace folder</label>
            <div className="row">
              <input
                id="ns-workspace"
                className="input grow mono"
                value={workspace}
                onChange={(e) => setWorkspace(e.target.value)}
                placeholder="/home/you/src/project"
                autoComplete="off"
                spellCheck={false}
              />
              <button type="button" className="btn" onClick={() => void pick()}>
                Select…
              </button>
            </div>
          </div>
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
        {problem && (agentOption?.problem || workspace !== "" || name !== "") ? <p className="muted">{problem}</p> : null}
        <ErrorNote error={error} title="Cannot create the sandbox" />
      </form>
    </Modal>
  );
}

// <Setup> is what the Sandboxes screen shows while there are no sandboxes:
// a short guide to the first sandbox. It checks the computer, and asks for
// the agent, the sign-in and the folder. Each step has a good default, and
// no step stops the user: the daemon checks the request.

import { type FormEvent, type ReactNode, useCallback, useEffect, useId, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { plural } from "../../lib/format.ts";
import type { JobItem } from "../../lib/jobs.ts";
import { href } from "../../lib/router.ts";
import { type doctor, SystemService } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { doctorBadge, DoctorStatusText } from "../settings/model.ts";
import { AgentPicker, useAgentOptions, useAgentTemplates } from "./AgentPicker.tsx";
import { findAgent } from "./agents.ts";
import { appliesTo, checkForm, newForm } from "./create.ts";
import { useComputer, useFolder } from "./folder.ts";
import { FolderField } from "./FolderField.tsx";
import { Modes } from "./model.ts";
import { createSandbox } from "./NewSandboxDialog.tsx";
import { SignIn } from "./SignIn.tsx";
import "./sandboxes.css";

function Step({ n, title, children, testId }: { n: number; title: string; children: ReactNode; testId: string }) {
  const id = useId();
  return (
    <section className="setup-step" aria-labelledby={id} data-testid={testId}>
      <span className="setup-number" aria-hidden="true">
        {n}
      </span>
      <div className="setup-body">
        <h2 id={id}>{title}</h2>
        {children}
      </div>
    </section>
  );
}

/** HostCheck runs the checks of "sandpit doctor" and shows only the problems. */
function HostCheck() {
  const [checks, setChecks] = useState<doctor.Check[] | null>(null);
  const [error, setError] = useState<AppError | null>(null);
  const [running, setRunning] = useState(true);
  const live = useRef(true);
  const run = useCallback(async () => {
    setRunning(true);
    setError(null);
    const r = await attempt(SystemService.Doctor());
    if (!live.current) {
      return;
    }
    setRunning(false);
    setError(r.error ?? null);
    setChecks(r.error ? null : (r.value ?? []));
  }, []);
  useEffect(() => {
    live.current = true;
    void run();
    return () => {
      live.current = false;
    };
  }, [run]);
  const problems = (checks ?? []).filter((c) => c.status !== "ok" && c.status !== "info");
  const failed = problems.filter((c) => c.status === "fail").length;
  return (
    <>
      <p role="status" data-testid="setup-check">
        {running
          ? "Sandpit checks this computer…"
          : checks === null
            ? "Sandpit cannot check this computer."
            : failed > 0
              ? `${plural(failed, "check", "checks")} failed. Correct ${failed === 1 ? "it" : "them"} before you make a sandbox.`
              : problems.length > 0
                ? `This computer is ready, with ${plural(problems.length, "warning", "warnings")}.`
                : "This computer is ready."}
      </p>
      <ErrorNote error={error} title="Cannot check this computer" />
      {!running && problems.length > 0 ? (
        <ul className="setup-problems">
          {problems.map((c, i) => (
            <li key={i} data-testid="setup-problem">
              <span className={`badge ${doctorBadge(c.status)}`}>{DoctorStatusText[c.status] ?? DoctorStatusText.warn}</span>
              <div>
                <strong>
                  <Untrusted value={c.name} max={Limits.short} />
                </strong>
                : <Untrusted value={c.message} max={Limits.message} />
                {c.hint ? (
                  <p className="muted">
                    <Untrusted value={c.hint} max={Limits.message} />
                  </p>
                ) : null}
              </div>
            </li>
          ))}
        </ul>
      ) : null}
      {!running && (error || problems.length > 0) ? (
        <div className="toolbar">
          <button type="button" className="btn small" onClick={() => void run()}>
            Check again
          </button>
          <a className="btn small" href={href("/settings/doctor")}>
            Show all checks
          </a>
        </div>
      ) : null}
    </>
  );
}

export interface SetupProps {
  /** onCreated gets the job that makes the sandbox. */
  onCreated: (job: JobItem) => void;
}

export function Setup({ onCreated }: SetupProps) {
  const templates = useAgentTemplates();
  const agents = useAgentOptions();
  const [agent, setAgent] = useState("claude");
  const [folder, setFolder] = useState("");
  const [mode, setMode] = useState("direct");
  const [error, setError] = useState<AppError | null>(null);
  const [saving, setSaving] = useState(false);
  const id = useId();
  const facts = useComputer();
  const found = useFolder(folder, facts);
  const { problems, missing, request } = checkForm({ ...newForm(), agent, mode, workspace: folder }, facts);
  const ready = !problems.workspace && !missing.workspace && !findAgent(agents, agent)?.problem;

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (!ready || saving) {
      return;
    }
    setSaving(true);
    setError(null);
    const r = await createSandbox(request);
    setSaving(false);
    if (r.job) {
      onCreated(r.job);
    } else {
      setError(r.error ?? null);
    }
  };

  return (
    <div className="setup" data-testid="setup">
      <p>You have no sandboxes. Make the first one in four steps. The agent then works in its own sandbox, and not on your computer.</p>
      <Step n={1} title="Check this computer" testId="setup-step-check">
        <HostCheck />
      </Step>
      <Step n={2} title="Select an agent" testId="setup-step-agent">
        <AgentPicker value={agent} onChange={setAgent} options={agents} templates={templates} />
      </Step>
      <Step n={3} title="Sign in" testId="setup-step-secret">
        <SignIn key={agent} agent={agent} testId="setup" />
      </Step>
      <Step n={4} title="Select a folder" testId="setup-step-folder">
        <form id={`${id}-form`} className="setup-form" onSubmit={(e) => void submit(e)}>
          {appliesTo(mode).folder ? (
            <FolderField id="setup-workspace" value={folder} onChange={setFolder} onError={setError} mode={mode} problem={problems.workspace} folder={found} />
          ) : null}
          <div className="field">
            <label htmlFor={`${id}-mode`}>Mode</label>
            <select id={`${id}-mode`} className="input setup-short" value={mode} onChange={(e) => setMode(e.target.value)} data-testid="setup-mode">
              {Modes.map((m) => (
                <option key={m.mode} value={m.mode}>
                  {m.label}
                </option>
              ))}
            </select>
            <span className="help">{Modes.find((m) => m.mode === mode)?.help}</span>
          </div>
          <ErrorNote error={error} title="Cannot create the sandbox" />
          <div className="toolbar">
            <button type="submit" className="btn primary" disabled={!ready || saving} data-testid="setup-create">
              {saving ? "Checking…" : "Create the sandbox"}
            </button>
          </div>
        </form>
      </Step>
    </div>
  );
}

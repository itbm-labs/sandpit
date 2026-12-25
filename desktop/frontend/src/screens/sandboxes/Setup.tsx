// <Setup> is what the Sandboxes screen shows while there are no sandboxes:
// a short guide to the first sandbox. It checks the computer, and asks for
// the agent, the sign-in and the folder. Each step has a good default, and
// no step stops the user: the daemon checks the request.

import { type FormEvent, type ReactNode, useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt, useCall } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { EventTypes, useEvents } from "../../lib/events.ts";
import { plural } from "../../lib/format.ts";
import type { JobItem } from "../../lib/jobs.ts";
import { href } from "../../lib/router.ts";
import { type api, type doctor, SecretService, SystemService } from "../../lib/services.ts";
import { hasUnsafe, Limits } from "../../lib/text.ts";
import { LoginDialog } from "../secrets/LoginDialog.tsx";
import { GlobalScope, loginMethods, serviceState } from "../secrets/model.ts";
import { SetSecretDialog } from "../secrets/SetSecretDialog.tsx";
import { doctorBadge, DoctorStatusText } from "../settings/model.ts";
import { AgentPicker, useAgentTemplates } from "./AgentPicker.tsx";
import { FolderField } from "./FolderField.tsx";
import { Agents, Modes } from "./model.ts";
import { createSandbox } from "./NewSandboxDialog.tsx";
import "../secrets/secrets.css";
import "./sandboxes.css";

/** serviceLabels are the names of the model providers and agents that have an account. */
const serviceLabels: Readonly<Record<string, string>> = {
  anthropic: "Anthropic",
  openai: "OpenAI",
  google: "Google",
  copilot: "GitHub Copilot",
  kiro: "Kiro",
  openrouter: "OpenRouter",
  groq: "Groq",
  mistral: "Mistral",
  xai: "xAI",
};

function labelOf(service: string): string {
  return Object.hasOwn(serviceLabels, service) ? serviceLabels[service] : service;
}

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
                <Untrusted value={c.message} max={Limits.message} />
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

/** SignIn shows if the agent has a secret for its model, and sets one. */
function SignIn({ agent }: { agent: string }) {
  const info = Agents.find((a) => a.name === agent);
  const { data, error, reload } = useCall(async () => {
    const [services, secrets] = await Promise.all([SecretService.Services(), SecretService.List()]);
    return { services: services ?? [], secrets: secrets ?? [] };
  }, []);
  const [picked, setPicked] = useState("");
  const [dialog, setDialog] = useState<"login" | "key" | null>(null);
  const id = useId();
  useEvents({ types: [EventTypes.oauthLogin, EventTypes.oauthRefresh] }, reload, reload);

  const services = useMemo(
    () => (info?.services ?? []).map((n) => data?.services.find((s) => s.name === n)).filter((s): s is api.Service => !!s && s.available !== false),
    [data, info],
  );
  if (!info || info.services.length === 0) {
    return <p>The shell needs no sign-in.</p>;
  }
  if (error) {
    return <ErrorNote error={error} title="Cannot read the secrets" />;
  }
  if (!data) {
    return <p className="muted">Loading the secrets…</p>;
  }
  const stateOf = (s: api.Service) => serviceState(s, data.secrets);
  const usable = (s: api.Service) => stateOf(s).kind === "set" || stateOf(s).kind === "signed-in";
  const svc = services.find((s) => s.name === picked) ?? services.find(usable) ?? services[0];
  if (!svc) {
    return (
      <p>
        This version of the daemon does not know the service of this agent. Sign in in the terminal of the sandbox.
      </p>
    );
  }
  const st = stateOf(svc);
  const label = labelOf(svc.name);
  const canLogin = loginMethods(svc).length > 0;
  return (
    <>
      {services.length > 1 ? (
        <div className="field">
          <label htmlFor={`${id}-service`}>Model provider</label>
          <select id={`${id}-service`} className="input setup-short" value={svc.name} onChange={(e) => setPicked(e.target.value)} data-testid="setup-service">
            {services.map((s) => (
              <option key={s.name} value={s.name}>
                {labelOf(s.name)}
                {usable(s) ? " (ready)" : ""}
              </option>
            ))}
          </select>
        </div>
      ) : null}
      <p role="status" data-testid="setup-secret" data-state={st.kind}>
        {st.kind === "signed-in" ? (
          <>
            You are signed in to {label}
            {st.email ? (
              <>
                {" "}
                as <Untrusted value={st.email} max={128} />
              </>
            ) : null}
            .
          </>
        ) : st.kind === "set" ? (
          `Sandpit has a key for ${label}.`
        ) : st.kind === "needs-login" ? (
          `The sign-in to ${label} is old. Sign in again.`
        ) : (
          `${info.label} needs ${canLogin ? `an account or an API key of ${label}` : `an API key of ${label}`}.`
        )}
      </p>
      {st.kind === "set" || st.kind === "signed-in" ? null : (
        <>
          <div className="toolbar">
            {canLogin ? (
              <button type="button" className="btn" onClick={() => setDialog("login")}>
                Sign in to {label}
              </button>
            ) : null}
            <button type="button" className="btn" onClick={() => setDialog("key")}>
              Set an API key
            </button>
          </div>
          <p className="muted">
            Sandpit keeps the secret on this computer, and the sandbox gets only a placeholder. You can skip this step and do it later in{" "}
            <a href={href("/secrets")}>Secrets</a>.
          </p>
        </>
      )}
      {dialog === "login" ? <LoginDialog service={svc} scopes={[GlobalScope]} onClose={() => setDialog(null)} onDone={reload} /> : null}
      {dialog === "key" ? (
        <SetSecretDialog
          name={svc.name}
          scopes={[GlobalScope]}
          scope={GlobalScope}
          fixedScope
          onClose={() => setDialog(null)}
          onDone={() => {
            setDialog(null);
            reload();
          }}
        />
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
  const [agent, setAgent] = useState("claude");
  const [folder, setFolder] = useState("");
  const [mode, setMode] = useState("direct");
  const [error, setError] = useState<AppError | null>(null);
  const [saving, setSaving] = useState(false);
  const id = useId();
  const needsFolder = mode !== "mountless";
  const bad = hasUnsafe(folder);
  const ready = !bad && (!needsFolder || folder.trim() !== "");

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (!ready || saving) {
      return;
    }
    setSaving(true);
    setError(null);
    const r = await createSandbox({
      agent,
      mode: mode as api.WorkspaceMode,
      start: true,
      workspace: needsFolder ? folder.trim() : undefined,
    });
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
        <AgentPicker value={agent} onChange={setAgent} templates={templates} />
      </Step>
      <Step n={3} title="Sign in" testId="setup-step-secret">
        <SignIn key={agent} agent={agent} />
      </Step>
      <Step n={4} title="Select a folder" testId="setup-step-folder">
        <form id={`${id}-form`} className="setup-form" onSubmit={(e) => void submit(e)}>
          {needsFolder ? <FolderField id="setup-workspace" value={folder} onChange={setFolder} onError={setError} /> : null}
          {bad ? <p className="muted">Remove the control characters from the folder.</p> : null}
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

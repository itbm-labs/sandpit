// <SignIn> shows if the agent of a new sandbox has a secret for its model,
// and lets the user sign in or set a key. The guide to the first sandbox
// shows it as a step, and the "New sandbox" dialog as a line under the
// agents (compact).

import { useId, useMemo, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { useCall } from "../../lib/call.ts";
import { EventTypes, useEvents } from "../../lib/events.ts";
import { href } from "../../lib/router.ts";
import { type api, SecretService } from "../../lib/services.ts";
import { LoginDialog } from "../secrets/LoginDialog.tsx";
import { GlobalScope, loginMethods, serviceState } from "../secrets/model.ts";
import { SetSecretDialog } from "../secrets/SetSecretDialog.tsx";
import { Agents } from "./model.ts";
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
  cursor: "Cursor",
  factory: "Factory",
};

function labelOf(service: string): string {
  return Object.hasOwn(serviceLabels, service) ? serviceLabels[service] : service;
}

export interface SignInProps {
  /** agent is the name of the agent. Give the component a key with this name too, so that each agent starts new. */
  agent: string;
  /** compact shows the state as one line with links. */
  compact?: boolean;
  /** testId starts the test IDs of the state and of the list of providers. */
  testId: string;
}

export function SignIn({ agent, compact, testId }: SignInProps) {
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
  const text = compact ? "signin" : undefined;
  if (!info) {
    // An agent file of the user, or a built-in agent of a newer daemon.
    return (
      <p className={text}>
        If this agent needs an account or an API key, set it in <a href={href("/secrets")}>Secrets</a>, or sign in in the terminal of the sandbox.
      </p>
    );
  }
  if (info.services.length === 0) {
    return <p className={text}>The shell needs no sign-in.</p>;
  }
  if (error) {
    return <ErrorNote error={error} title="Cannot read the secrets" />;
  }
  if (!data) {
    return <p className={compact ? "signin muted" : "muted"}>Loading the secrets…</p>;
  }
  const stateOf = (s: api.Service) => serviceState(s, data.secrets);
  const usable = (s: api.Service) => stateOf(s).kind === "set" || stateOf(s).kind === "signed-in";
  const svc = services.find((s) => s.name === picked) ?? services.find(usable) ?? services[0];
  if (!svc) {
    return (
      <p className={text}>This version of the daemon does not know the service of this agent. Sign in in the terminal of the sandbox.</p>
    );
  }
  const st = stateOf(svc);
  const ready = usable(svc);
  const label = labelOf(svc.name);
  const canLogin = loginMethods(svc).length > 0;
  const buttonClass = compact ? "link-btn" : "btn";
  const buttons = ready ? null : (
    <>
      {canLogin ? (
        <button type="button" className={buttonClass} onClick={() => setDialog("login")}>
          Sign in to {label}
        </button>
      ) : null}
      <button type="button" className={buttonClass} onClick={() => setDialog("key")}>
        Set an API key
      </button>
    </>
  );
  const provider =
    services.length > 1 ? (
      <select
        id={`${id}-service`}
        className={compact ? "input signin-service" : "input setup-short"}
        aria-label={compact ? "Model provider" : undefined}
        value={svc.name}
        onChange={(e) => setPicked(e.target.value)}
        data-testid={`${testId}-service`}
      >
        {services.map((s) => (
          <option key={s.name} value={s.name}>
            {labelOf(s.name)}
            {usable(s) ? " (ready)" : ""}
          </option>
        ))}
      </select>
    ) : null;
  const status = (
    <p role="status" data-testid={`${testId}-secret`} data-state={st.kind}>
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
  );
  return (
    <>
      {compact ? (
        <div className={ready ? "signin ready" : "signin"}>
          {status}
          {buttons}
          {provider}
        </div>
      ) : (
        <>
          {provider ? (
            <div className="field">
              <label htmlFor={`${id}-service`}>Model provider</label>
              {provider}
            </div>
          ) : null}
          {status}
          {buttons ? (
            <>
              <div className="toolbar">{buttons}</div>
              <p className="muted">
                Sandpit keeps the secret on this computer, and the sandbox gets only a placeholder. You can skip this step and do it later in{" "}
                <a href={href("/secrets")}>Secrets</a>.
              </p>
            </>
          ) : null}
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

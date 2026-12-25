// The Secrets screen: the built-in credential services with the state of
// their secret, the custom secrets, and the service secrets of single
// sandboxes. Set, Sign in, Change the value, Use a helper and Remove. A
// secret can also get its value from a credential helper on the host
// (HelperDialog.tsx); such a secret takes no value. The daemon keeps
// each value in the keychain of the host, and a sandbox gets only a
// placeholder. No value ever comes back from the daemon, and the app keeps
// no value in its state: the password fields are cleared at once.
//
// The tab "MCP servers" (/secrets/mcp, McpServers.tsx) shows the MCP
// server definitions.

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ConfirmDialog } from "../../components/ConfirmDialog.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Page } from "../../components/Page.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { checkDaemon, useDaemon } from "../../lib/daemon.ts";
import { type AppError, Codes, toAppError } from "../../lib/errors.ts";
import { EventTypes, useEvents } from "../../lib/events.ts";
import { formatAge, formatTime } from "../../lib/format.ts";
import { type api, SandboxService, SecretService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import type { ScreenProps } from "../../routes.tsx";
import { CustomSecretDialog } from "./CustomSecretDialog.tsx";
import { HelperDialog, type HelperTarget } from "./HelperDialog.tsx";
import { LoginDialog } from "./LoginDialog.tsx";
import {
  customSecrets,
  GlobalScope,
  HelperValueBlock,
  isHelperSecret,
  loginMethods,
  sandboxServiceSecrets,
  scopeLabel,
  scopeOptions,
  secretProblem,
  serviceState,
  summary,
} from "./model.ts";
import { McpServersTab } from "./McpServers.tsx";
import { SetSecretDialog } from "./SetSecretDialog.tsx";
import { SecretsTabs } from "./Tabs.tsx";
import "./secrets.css";

interface Data {
  services: api.Service[];
  secrets: api.Secret[];
}

/** Dialog is the dialog that shows. */
type Dialog =
  | { kind: "set"; name: string; scope: string; custom: boolean; fixedScope: boolean }
  | { kind: "custom" }
  | { kind: "login"; service: api.Service }
  | { kind: "helper"; target?: HelperTarget }
  | { kind: "remove"; secret: api.Secret };

/** SecretsScreen shows the tab of the route: the secrets, or the MCP servers. */
export default function SecretsScreen({ params }: ScreenProps) {
  return params.tab === "mcp" ? <McpServersTab /> : <SecretsTab />;
}

function SecretsTab() {
  const daemon = useDaemon();
  // offline tells that the daemon does not answer. Until the first answer,
  // the screen assumes that it answers.
  const offline = daemon.known && !daemon.connected;
  const [data, setData] = useState<Data | null>(null);
  const [sandboxes, setSandboxes] = useState<string[]>([]);
  const [loadError, setLoadError] = useState<AppError | null>(null);
  const [failure, setFailure] = useState<{ title: string; error: AppError } | null>(null);
  const [dialog, setDialog] = useState<Dialog | null>(null);
  const [note, setNote] = useState("");
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const load = useCallback(async () => {
    try {
      const [services, secrets] = await Promise.all([SecretService.Services(), SecretService.List()]);
      if (!live.current) {
        return;
      }
      setData({ services: services ?? [], secrets: secrets ?? [] });
      setLoadError(null);
    } catch (err) {
      if (!live.current) {
        return;
      }
      const e = toAppError(err);
      setLoadError(e);
      if (e.code === Codes.unavailable) {
        void checkDaemon();
      }
    }
    // The sandbox names are only for the scope choice: a failure leaves the
    // global scope.
    const r = await attempt(SandboxService.List());
    if (live.current) {
      setSandboxes((r.value ?? []).map((row) => row.sandbox.name));
    }
  }, []);

  useEffect(() => {
    if (!offline) {
      void load();
    }
  }, [load, offline]);

  // A login or a token refresh changes the state of a service.
  useEvents({ types: [EventTypes.oauthLogin, EventTypes.oauthRefresh] }, () => void load(), () => void load());

  const scopes = useMemo(() => scopeOptions(sandboxes), [sandboxes]);
  const services = useMemo(() => [...(data?.services ?? [])].sort((a, b) => a.name.localeCompare(b.name, "en")), [data]);
  const secrets = useMemo(() => data?.secrets ?? [], [data]);
  const custom = useMemo(() => customSecrets(secrets), [secrets]);
  const perSandbox = useMemo(() => sandboxServiceSecrets(secrets), [secrets]);

  const done = (text: string) => {
    setDialog(null);
    setNote(text);
    void load();
  };

  const remove = async (sec: api.Secret) => {
    setDialog(null);
    setFailure(null);
    const r = await attempt(SecretService.Remove(sec.scope, sec.name));
    if (r.error) {
      setFailure({ title: "Cannot remove the secret", error: r.error });
    } else {
      setNote(`Removed the secret ${sec.name} (${scopeLabel(sec.scope)}).`);
    }
    void load();
  };

  return (
    <Page
      title="Secrets"
      testId="screen-secrets"
      subtitle={data ? summary(services, secrets) : "Loading the secrets…"}
      actions={
        <>
          <button type="button" className="btn" onClick={() => void load()} disabled={offline}>
            Refresh
          </button>
          <button type="button" className="btn" onClick={() => setDialog({ kind: "helper" })} disabled={offline} data-testid="use-helper">
            Use a credential helper
          </button>
          <button type="button" className="btn primary" onClick={() => setDialog({ kind: "custom" })} disabled={offline}>
            Add a custom secret
          </button>
        </>
      }
    >
      <SecretsTabs current="secrets" />
      {loadError && !offline ? <ErrorNote error={loadError} title="Cannot list the secrets" /> : null}
      {failure ? <ErrorNote error={failure.error} title={failure.title} onDismiss={() => setFailure(null)} /> : null}
      {note ? (
        <div className="note info" role="status" data-testid="secrets-note">
          <p>
            <Untrusted value={note} max={Limits.message} />
          </p>
          <button type="button" className="btn small" onClick={() => setNote("")} aria-label="Close the message">
            Close
          </button>
        </div>
      ) : null}

      <section className="secrets-section" aria-labelledby="secrets-services">
        <h2 id="secrets-services">Services</h2>
        <p className="muted">
          Sandpit keeps each key and each login in the keychain of this computer. A sandbox gets only a placeholder, and the
          gateway puts the real value into the requests to the hosts of the service.
        </p>
        <div className="table-wrap">
          <table className="table" data-testid="services-table">
            <thead>
              <tr>
                <th scope="col">Service</th>
                <th scope="col">Variables</th>
                <th scope="col">Hosts</th>
                <th scope="col">State</th>
                <th scope="col" className="num">
                  <span className="muted">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {services.map((svc) => (
                <ServiceRow
                  key={svc.name}
                  svc={svc}
                  secrets={secrets}
                  disabled={offline}
                  onSet={() => setDialog({ kind: "set", name: svc.name, scope: GlobalScope, custom: false, fixedScope: false })}
                  onLogin={() => setDialog({ kind: "login", service: svc })}
                  onHelper={() => setDialog({ kind: "helper", target: { kind: "service", name: svc.name } })}
                  onRemove={(sec) => setDialog({ kind: "remove", secret: sec })}
                />
              ))}
              {services.length === 0 ? (
                <tr>
                  <td colSpan={5} className="empty">
                    {data ? "The daemon reports no services." : "Loading…"}
                  </td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
      </section>

      <section className="secrets-section" aria-labelledby="secrets-custom">
        <h2 id="secrets-custom">Custom secrets</h2>
        <div className="table-wrap">
          <table className="table" data-testid="custom-table">
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col">Scope</th>
                <th scope="col">Host</th>
                <th scope="col">Variables</th>
                <th scope="col">Changed</th>
                <th scope="col" className="num">
                  <span className="muted">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {custom.map((sec) => (
                <tr key={`${sec.scope}/${sec.name}`} data-testid="custom-row" data-name={sec.name}>
                  <td>
                    <span className="cell-clip name">
                      <Untrusted value={sec.name} max={128} />
                    </span>
                  </td>
                  <td>
                    <span className="cell-clip narrow">
                      <Untrusted value={scopeLabel(sec.scope)} max={64} />
                    </span>
                  </td>
                  <td>
                    <span className="cell-clip mono">
                      <Untrusted value={(sec.hosts ?? []).join(", ")} max={Limits.path} />
                    </span>
                  </td>
                  <td>
                    <span className="cell-clip mono">
                      <Untrusted value={(sec.env ?? []).join(", ")} max={Limits.path} empty="None" />
                    </span>
                    {isHelperSecret(sec) ? (
                      <span className="secrets-state">
                        <SecretBadge secret={sec} />
                      </span>
                    ) : null}
                    <ProblemBadge secret={sec} />
                  </td>
                  <td className="nowrap" title={formatTime(sec.updated_at)}>
                    {formatAge(sec.updated_at) || <span className="muted">-</span>}
                  </td>
                  <td>
                    <div className="actions">
                      <button
                        type="button"
                        className="btn small"
                        disabled={offline || isHelperSecret(sec)}
                        title={isHelperSecret(sec) ? HelperValueBlock : undefined}
                        onClick={() => setDialog({ kind: "set", name: sec.name, scope: sec.scope, custom: true, fixedScope: true })}
                        aria-label={`Change the value of ${sec.name}`}
                      >
                        Change the value
                      </button>
                      <button
                        type="button"
                        className="btn small"
                        disabled={offline}
                        onClick={() => setDialog({ kind: "helper", target: { kind: "custom", name: sec.name, scope: sec.scope } })}
                        aria-label={`Use a credential helper for ${sec.name}`}
                      >
                        Use a helper
                      </button>
                      <button
                        type="button"
                        className="btn small danger"
                        disabled={offline}
                        onClick={() => setDialog({ kind: "remove", secret: sec })}
                        aria-label={`Remove ${sec.name}`}
                      >
                        Remove
                      </button>
                    </div>
                  </td>
                </tr>
              ))}
              {custom.length === 0 ? (
                <tr>
                  <td colSpan={6} className="empty" data-testid="custom-empty">
                    {data ? (
                      <>
                        You have no custom secrets. Select <strong>Add a custom secret</strong> to give a key to one host.
                      </>
                    ) : (
                      "Loading…"
                    )}
                  </td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
      </section>

      {perSandbox.length > 0 ? (
        <section className="secrets-section" aria-labelledby="secrets-sandbox">
          <h2 id="secrets-sandbox">Secrets of one sandbox</h2>
          <p className="muted">
            These secrets take the place of the secret for all sandboxes in one sandbox, or in the sandboxes of one account.
          </p>
          <div className="table-wrap">
            <table className="table" data-testid="sandbox-secrets-table">
              <thead>
                <tr>
                  <th scope="col">Service</th>
                  <th scope="col">Sandbox</th>
                  <th scope="col">State</th>
                  <th scope="col">Changed</th>
                  <th scope="col" className="num">
                    <span className="muted">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {perSandbox.map((sec) => (
                  <tr key={`${sec.scope}/${sec.name}`} data-testid="sandbox-secret-row">
                    <td>
                      <Untrusted value={sec.name} max={128} />
                    </td>
                    <td>
                      <span className="cell-clip">
                        <Untrusted value={scopeLabel(sec.scope)} max={64} />
                      </span>
                    </td>
                    <td>
                      <SecretBadge secret={sec} />
                      <ProblemBadge secret={sec} />
                    </td>
                    <td className="nowrap" title={formatTime(sec.updated_at)}>
                      {formatAge(sec.updated_at) || <span className="muted">-</span>}
                    </td>
                    <td>
                      <div className="actions">
                        <button
                          type="button"
                          className="btn small"
                          disabled={offline || isHelperSecret(sec)}
                          title={isHelperSecret(sec) ? HelperValueBlock : undefined}
                          onClick={() => setDialog({ kind: "set", name: sec.name, scope: sec.scope, custom: false, fixedScope: true })}
                        >
                          Set
                        </button>
                        <button
                          type="button"
                          className="btn small"
                          disabled={offline}
                          onClick={() => setDialog({ kind: "helper", target: { kind: "service", name: sec.name, scope: sec.scope } })}
                        >
                          Use a helper
                        </button>
                        <button
                          type="button"
                          className="btn small danger"
                          disabled={offline}
                          onClick={() => setDialog({ kind: "remove", secret: sec })}
                        >
                          Remove
                        </button>
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      ) : null}

      {dialog?.kind === "set" ? (
        <SetSecretDialog
          name={dialog.name}
          custom={dialog.custom}
          scopes={scopes}
          scope={dialog.scope}
          fixedScope={dialog.fixedScope}
          onClose={() => setDialog(null)}
          onDone={() => done(dialog.custom ? `Changed the value of ${dialog.name}.` : `Set the secret of ${dialog.name}.`)}
        />
      ) : null}
      {dialog?.kind === "custom" ? (
        <CustomSecretDialog
          scopes={scopes}
          serviceNames={services.map((s) => s.name)}
          onClose={() => setDialog(null)}
          onDone={() => done("Added the custom secret.")}
        />
      ) : null}
      {dialog?.kind === "helper" ? (
        <HelperDialog
          target={dialog.target}
          services={services}
          customs={custom}
          scopes={scopes}
          onClose={() => setDialog(null)}
          onDone={(text) => done(text)}
        />
      ) : null}
      {dialog?.kind === "login" ? (
        <LoginDialog service={dialog.service} scopes={scopes} onClose={() => setDialog(null)} onDone={() => void load()} />
      ) : null}
      {dialog?.kind === "remove" ? (
        <ConfirmDialog
          title="Remove the secret?"
          confirmLabel="Remove"
          danger
          onConfirm={() => void remove(dialog.secret)}
          onCancel={() => setDialog(null)}
        >
          <p>
            Sandpit removes the secret <strong><Untrusted value={dialog.secret.name} max={128} /></strong> (
            <Untrusted value={scopeLabel(dialog.secret.scope)} max={64} />) from the keychain.
          </p>
          {dialog.secret.oauth ? (
            <p className="muted">This also removes the login. To use the service again, sign in again.</p>
          ) : null}
          {isHelperSecret(dialog.secret) ? (
            <p className="muted">This removes the link to the credential helper. The value in the helper stays.</p>
          ) : null}
          <p className="muted">Running sandboxes keep the placeholder, but the gateway has no value for it any more.</p>
        </ConfirmDialog>
      ) : null}
    </Page>
  );
}

interface ServiceRowProps {
  svc: api.Service;
  secrets: readonly api.Secret[];
  disabled: boolean;
  onSet: () => void;
  onLogin: () => void;
  onHelper: () => void;
  onRemove: (sec: api.Secret) => void;
}

function ServiceRow({ svc, secrets, disabled, onSet, onLogin, onHelper, onRemove }: ServiceRowProps) {
  const st = serviceState(svc, secrets);
  const available = svc.available !== false;
  const canLogin = available && loginMethods(svc).length > 0;
  const sec = st.kind === "unset" ? undefined : st.secret;
  return (
    <tr data-testid="service-row" data-name={svc.name} data-state={st.kind}>
      <td className="nowrap">
        <strong>
          <Untrusted value={svc.name} max={64} />
        </strong>
      </td>
      <td>
        <span className="cell-clip mono">
          <Untrusted value={(svc.env ?? []).join(", ")} max={Limits.path} empty="None" />
        </span>
      </td>
      <td>
        <span className="cell-clip mono">
          <Untrusted value={(svc.hosts ?? []).join(", ")} max={Limits.path} />
        </span>
      </td>
      <td data-testid="service-state">
        {!available ? (
          <span className="muted">Not in this version</span>
        ) : sec ? (
          <>
            <SecretBadge secret={sec} />
            <ProblemBadge secret={sec} />
          </>
        ) : (
          <span className="muted">Not set</span>
        )}
      </td>
      <td>
        <div className="actions">
          <button
            type="button"
            className="btn small"
            disabled={disabled || !available || isHelperSecret(sec)}
            title={isHelperSecret(sec) ? HelperValueBlock : undefined}
            onClick={onSet}
            aria-label={`Set the API key of ${svc.name}`}
          >
            Set key
          </button>
          {canLogin ? (
            <button
              type="button"
              className="btn small"
              disabled={disabled}
              onClick={onLogin}
              aria-label={`Sign in to ${svc.name}`}
            >
              Sign in
            </button>
          ) : null}
          {available ? (
            <button
              type="button"
              className="btn small"
              disabled={disabled}
              onClick={onHelper}
              aria-label={`Use a credential helper for ${svc.name}`}
            >
              Use a helper
            </button>
          ) : null}
          {sec ? (
            <button
              type="button"
              className="btn small danger"
              disabled={disabled}
              onClick={() => onRemove(sec)}
              aria-label={`Remove the secret of ${svc.name}`}
            >
              Remove
            </button>
          ) : null}
        </div>
      </td>
    </tr>
  );
}

/** SecretBadge shows the state of a secret that exists. */
/**
 * ProblemBadge shows that a secret does not work: a server refused it, or its
 * credential helper failed. The text can have the name of a host from a sandbox.
 */
function ProblemBadge({ secret }: { secret: api.Secret }) {
  const p = secretProblem(secret);
  if (!p) {
    return null;
  }
  return (
    <span className="secrets-state" data-testid="secret-problem">
      <span className="badge bad">{p.label}</span>
      <span className="muted">
        <Untrusted value={p.text} max={Limits.message} />
      </span>
    </span>
  );
}

function SecretBadge({ secret }: { secret: api.Secret }) {
  const store = secret.store ? `Store: ${cleanText(secret.store, 128)}` : undefined;
  if (isHelperSecret(secret)) {
    return (
      <span className="secrets-state" title="The daemon asks the credential helper for the value when a sandbox needs it." data-testid="helper-badge">
        <span className="badge info">Helper</span>
        <span className="cell-clip mono">
          <Untrusted value={secret.helper} max={32} />
        </span>
      </span>
    );
  }
  if (secret.oauth?.needs_login) {
    return (
      <span className="badge warn" title="The tokens do not work any more. Sign in again.">
        Sign in again
      </span>
    );
  }
  if (secret.oauth) {
    const origin = secret.oauth.origin === "sandbox" ? "Login in a sandbox" : "Login on this computer";
    return (
      <span className="secrets-state" title={store}>
        <span className="badge ok">Signed in</span>
        {secret.oauth.account_email ? (
          <span className="cell-clip">
            <Untrusted value={secret.oauth.account_email} max={256} />
          </span>
        ) : null}
        <span className="muted secrets-origin">{origin}</span>
      </span>
    );
  }
  return (
    <span className="badge ok" title={store}>
      Set
    </span>
  );
}

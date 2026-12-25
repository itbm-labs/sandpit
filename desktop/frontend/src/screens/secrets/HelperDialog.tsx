// The "Use a credential helper" dialog. A credential helper is a program
// on the host of the daemon (sandpit-credential-NAME) that gives the value
// of a secret, for example from a password manager. The secret then keeps
// only a link: the name of the helper and the key of the value in the
// helper. The dialog links a built-in service, a custom secret that
// exists, or a new custom secret to a key of a helper.
//
// The names, the keys and the descriptions of the helpers come from the
// host, so they show only through <Untrusted>. The dialog never sees a
// value.

import { type FormEvent, useId, useMemo, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Modal } from "../../components/Modal.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt, useCall } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { type api, type HelperKeys, SecretService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import {
  type CustomForm,
  customProblem,
  customSpec,
  DefaultPrefix,
  GlobalScope,
  helperCache,
  helperKeyProblem,
  MaxHelperCache,
  MaxHelperKey,
  MinHelperCache,
  scopeLabel,
} from "./model.ts";

/** HelperTarget is the secret that the dialog links to a helper. */
export type HelperTarget =
  | { kind: "service"; name: string; scope?: string }
  | { kind: "custom"; name: string; scope: string }
  | { kind: "new" };

export interface HelperDialogProps {
  /** target is the secret of a row. Without it, the user selects the secret. */
  target?: HelperTarget;
  services: readonly api.Service[];
  /** customs are the custom secrets that exist. */
  customs: readonly api.Secret[];
  scopes: readonly string[];
  onClose: () => void;
  /** onDone gets the text of the message to show. */
  onDone: (text: string) => void;
}

/** choiceKey returns the value of the secret select for a target. */
function choiceKey(t: HelperTarget): string {
  switch (t.kind) {
    case "service":
      return `service\n${t.name}`;
    case "custom":
      return `custom\n${t.scope}\n${t.name}`;
  }
  return "new";
}

/** targetOf returns the target of a value of the secret select. */
function targetOf(key: string): HelperTarget {
  const [kind, a = "", b = ""] = key.split("\n");
  if (kind === "service") {
    return { kind: "service", name: a };
  }
  if (kind === "custom") {
    return { kind: "custom", scope: a, name: b };
  }
  return { kind: "new" };
}

export function HelperDialog({ target, services, customs, scopes, onClose, onDone }: HelperDialogProps) {
  const ids = useId();
  const helpers = useCall(() => SecretService.Helpers(), []);
  const [choice, setChoice] = useState(() => choiceKey(target ?? (services[0] ? { kind: "service", name: services[0].name } : { kind: "new" })));
  const chosen = useMemo(() => targetOf(choice), [choice]);
  const fixedScope = chosen.kind === "custom" ? chosen.scope : target?.kind === "service" ? target.scope : undefined;
  const [scope, setScope] = useState(fixedScope ?? scopes[0] ?? GlobalScope);
  const [form, setForm] = useState<CustomForm>({ name: "", host: "", env: "", prefix: "" });
  const [helper, setHelper] = useState("");
  const [key, setKey] = useState("");
  const [cache, setCache] = useState("");
  const [keys, setKeys] = useState<{ helper: string; list: HelperKeys } | null>(null);
  const [keysError, setKeysError] = useState<AppError | null>(null);
  const [listing, setListing] = useState(false);
  const [tried, setTried] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<AppError | null>(null);

  const helperList = helpers.data ?? [];
  // The first helper is the default, so that the user can save at once.
  const selectedHelper = helper !== "" ? helper : (helperList[0]?.name ?? "");
  const serviceNames = services.map((s) => s.name);
  const formProblem = chosen.kind === "new" ? customProblem(form, serviceNames) : "";
  const keyProblem = helperKeyProblem(key);
  const cacheTime = helperCache(cache);
  const problem =
    formProblem || (selectedHelper === "" ? "Select a credential helper." : "") || keyProblem || cacheTime.problem;
  const secretName = chosen.kind === "new" ? form.name.trim() : chosen.name;
  const secretScope = fixedScope ?? scope;
  const shownKeys = keys && keys.helper === selectedHelper ? keys.list : null;

  const setField = (k: keyof CustomForm) => (e: { target: { value: string } }) => setForm((f) => ({ ...f, [k]: e.target.value }));

  const listKeys = async () => {
    if (selectedHelper === "") {
      return;
    }
    setListing(true);
    setKeysError(null);
    setKeys(null);
    const r = await attempt(SecretService.HelperKeys(selectedHelper));
    setListing(false);
    if (r.error) {
      setKeysError(r.error);
      return;
    }
    setKeys({ helper: selectedHelper, list: r.value ?? { keys: [], more: 0 } });
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setTried(true);
    if (saving || problem) {
      return;
    }
    setSaving(true);
    setError(null);
    const ref: api.SecretHelperRef = { helper: selectedHelper, key };
    if (cacheTime.seconds > 0) {
      ref.cache_seconds = cacheTime.seconds;
    }
    const r =
      chosen.kind === "new"
        ? await attempt(SecretService.SetCustomHelper(secretScope, secretName, customSpec(form), ref))
        : await attempt(SecretService.UseHelper(secretScope, secretName, ref));
    setSaving(false);
    if (r.error) {
      setError(r.error);
      return;
    }
    onDone(`The secret ${secretName} now gets its value from the helper ${selectedHelper}. Scope: ${scopeLabel(secretScope)}.`);
  };

  return (
    <Modal
      title="Use a credential helper"
      onClose={onClose}
      testId="helper-dialog"
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" form={`${ids}-form`} className="btn primary" disabled={saving || helperList.length === 0} data-testid="helper-save">
            {saving ? "Saving…" : "Use the helper"}
          </button>
        </>
      }
    >
      <form id={`${ids}-form`} className="secrets-form" onSubmit={(e) => void submit(e)} data-testid="helper-form">
        <p className="muted">
          A credential helper is a program on this computer that gives the value of a secret, for example from a password manager. Sandpit then
          keeps no value in the keychain. The daemon asks the helper for the value when a sandbox needs it.
        </p>

        {target ? (
          <p data-testid="helper-target">
            Secret: <strong><Untrusted value={secretName} max={128} /></strong>
            {fixedScope !== undefined ? (
              <>
                {" "}
                (<Untrusted value={scopeLabel(fixedScope)} max={64} />)
              </>
            ) : null}
          </p>
        ) : (
          <div className="field">
            <label htmlFor={`${ids}-secret`}>Secret</label>
            <select
              id={`${ids}-secret`}
              className="input"
              value={choice}
              onChange={(e) => setChoice(e.target.value)}
              data-autofocus
              data-testid="helper-secret"
            >
              {services.length > 0 ? (
                <optgroup label="Services">
                  {services.map((s) => (
                    <option key={s.name} value={choiceKey({ kind: "service", name: s.name })}>
                      {cleanText(s.name, 64)}
                    </option>
                  ))}
                </optgroup>
              ) : null}
              {customs.length > 0 ? (
                <optgroup label="Custom secrets">
                  {customs.map((s) => (
                    <option key={`${s.scope}/${s.name}`} value={choiceKey({ kind: "custom", scope: s.scope, name: s.name })}>
                      {cleanText(`${s.name} (${scopeLabel(s.scope)})`, 200)}
                    </option>
                  ))}
                </optgroup>
              ) : null}
              <option value="new">A new custom secret</option>
            </select>
          </div>
        )}

        {fixedScope === undefined ? (
          <div className="field">
            <label htmlFor={`${ids}-scope`}>Scope</label>
            <select id={`${ids}-scope`} className="input" value={scope} onChange={(e) => setScope(e.target.value)}>
              {scopes.map((s) => (
                <option key={s} value={s}>
                  {scopeLabel(s)}
                </option>
              ))}
            </select>
          </div>
        ) : null}

        {chosen.kind === "new" ? (
          <fieldset className="secrets-methods" data-testid="helper-new">
            <legend>The new custom secret</legend>
            <div className="field">
              <label htmlFor={`${ids}-name`}>Name</label>
              <input
                id={`${ids}-name`}
                className="input"
                value={form.name}
                onChange={setField("name")}
                placeholder="jira"
                autoComplete="off"
                spellCheck={false}
                maxLength={128}
              />
            </div>
            <div className="field">
              <label htmlFor={`${ids}-host`}>Host</label>
              <input
                id={`${ids}-host`}
                className="input mono"
                value={form.host}
                onChange={setField("host")}
                placeholder="jira.example.com"
                autoComplete="off"
                spellCheck={false}
                maxLength={260}
              />
              <span className="help">The one host that gets the value, with an optional :port.</span>
            </div>
            <div className="field">
              <label htmlFor={`${ids}-env`}>Variables</label>
              <input
                id={`${ids}-env`}
                className="input mono"
                value={form.env}
                onChange={setField("env")}
                placeholder="JIRA_TOKEN"
                autoComplete="off"
                spellCheck={false}
              />
              <span className="help">The guest variables that get the placeholder. Separate names with commas or spaces.</span>
            </div>
            <div className="field">
              <label htmlFor={`${ids}-prefix`}>Placeholder prefix</label>
              <input
                id={`${ids}-prefix`}
                className="input mono"
                value={form.prefix}
                onChange={setField("prefix")}
                placeholder={DefaultPrefix}
                autoComplete="off"
                spellCheck={false}
                maxLength={32}
              />
            </div>
          </fieldset>
        ) : null}

        <div className="field">
          <label htmlFor={`${ids}-helper`}>Helper</label>
          {helpers.error ? <ErrorNote error={helpers.error} title="Cannot list the credential helpers" /> : null}
          {!helpers.error && helpers.data && helperList.length === 0 ? (
            <p className="note warn" data-testid="helper-none">
              The daemon finds no credential helper. Put a program sandpit-credential-NAME into the folder of the setting
              credential_helpers.dirs, for example ~/.config/sandpit/helpers. Your organisation can also limit the helpers.
            </p>
          ) : null}
          <select
            id={`${ids}-helper`}
            className="input"
            value={selectedHelper}
            onChange={(e) => {
              setHelper(e.target.value);
              setKeysError(null);
            }}
            disabled={helperList.length === 0}
            data-testid="helper-name"
          >
            {helpers.loading && !helpers.data ? <option value="">Loading…</option> : null}
            {helperList.map((h) => (
              <option key={h.name} value={h.name}>
                {cleanText(h.version ? `${h.name} (${h.version})` : h.name, 100)}
              </option>
            ))}
          </select>
          {helperList.find((h) => h.name === selectedHelper)?.path ? (
            <span className="help mono">
              <Untrusted value={helperList.find((h) => h.name === selectedHelper)?.path} max={Limits.path} />
            </span>
          ) : null}
          {helperList.find((h) => h.name === selectedHelper)?.problem ? (
            <p className="note warn" data-testid="helper-problem">
              The daemon does not run this helper: <Untrusted value={helperList.find((h) => h.name === selectedHelper)?.problem} max={Limits.message} />
            </p>
          ) : null}
        </div>

        <div className="field">
          <label htmlFor={`${ids}-key`}>Key</label>
          <div className="helper-key-row">
            <input
              id={`${ids}-key`}
              className="input mono"
              value={key}
              onChange={(e) => setKey(e.target.value)}
              placeholder="work/jira"
              autoComplete="off"
              spellCheck={false}
              maxLength={MaxHelperKey}
              data-testid="helper-key"
            />
            <button type="button" className="btn" onClick={() => void listKeys()} disabled={listing || selectedHelper === ""} data-testid="helper-list-keys">
              {listing ? "Listing…" : "List the keys"}
            </button>
          </div>
          <span className="help">The key tells the helper which value to give, for example the path of an item in the password manager.</span>
        </div>
        {keysError ? (
          <div data-testid="helper-keys-error">
            <ErrorNote error={keysError} title="The helper cannot list its keys" onDismiss={() => setKeysError(null)} />
            <p className="muted">Type the key in the field.</p>
          </div>
        ) : null}
        {shownKeys ? (
          <div className="helper-keys" data-testid="helper-keys">
            {(shownKeys.keys ?? []).length === 0 ? <p className="muted">The helper has no keys.</p> : null}
            <ul>
              {(shownKeys.keys ?? []).map((k) => (
                <li key={k.key}>
                  <button
                    type="button"
                    className={`helper-key ${k.key === key ? "chosen" : ""}`}
                    onClick={() => setKey(k.key)}
                    data-testid="helper-key-item"
                  >
                    <span className="mono">
                      <Untrusted value={k.key} max={Limits.short} />
                    </span>
                    {k.description ? (
                      <span className="muted">
                        <Untrusted value={k.description} max={Limits.short} />
                      </span>
                    ) : null}
                  </button>
                </li>
              ))}
            </ul>
            {shownKeys.more > 0 ? <p className="muted">{`The list leaves out ${shownKeys.more} more keys. Type a key that is not in the list.`}</p> : null}
          </div>
        ) : null}

        <div className="field">
          <label htmlFor={`${ids}-cache`}>Cache time in seconds</label>
          <input
            id={`${ids}-cache`}
            className="input settings-short"
            value={cache}
            onChange={(e) => setCache(e.target.value)}
            inputMode="numeric"
            placeholder="Daemon default"
            autoComplete="off"
            maxLength={6}
            data-testid="helper-cache"
          />
          <span className="help">{`Optional. Leave it empty to use the setting credential_helpers.cache_ttl, or give ${MinHelperCache} to ${MaxHelperCache} seconds.`}</span>
        </div>

        <p className="note info">
          The daemon removes the value that the secret has in the keychain now. The value in the helper stays. To give the secret a value again,
          remove the secret first.
        </p>
        {tried && problem ? (
          <p className="secrets-problem" role="alert" data-testid="helper-problem">
            {problem}
          </p>
        ) : null}
        <ErrorNote error={error} title="Cannot link the secret to the helper" />
      </form>
    </Modal>
  );
}

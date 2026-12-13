// The dialog that sets the value of a secret: the API key of a service, or
// a new value of a custom secret. The value goes from the password field
// straight to SecretService.Set, and the field is empty before the call
// starts. The daemon keeps the value in the keychain of the host.

import { type FormEvent, useId, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Modal } from "../../components/Modal.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { SecretService } from "../../lib/services.ts";
import { scopeLabel, valueHelp, valueProblem } from "./model.ts";
import { SecretField, useSecretField } from "./SecretField.tsx";

export interface SetSecretDialogProps {
  /** name is the name of the service or of the custom secret. */
  name: string;
  /** custom tells that the secret is a custom secret. */
  custom?: boolean;
  /** scopes are the scopes that the user can select. */
  scopes: readonly string[];
  /** scope is the scope at the start. */
  scope: string;
  /** fixedScope shows the scope as text, with no choice. */
  fixedScope?: boolean;
  onClose: () => void;
  /** onDone runs after the daemon took the value. */
  onDone: () => void;
}

export function SetSecretDialog({ name, custom, scopes, scope: startScope, fixedScope, onClose, onDone }: SetSecretDialogProps) {
  const ids = useId();
  const field = useSecretField();
  const [scope, setScope] = useState(startScope);
  const [problem, setProblem] = useState("");
  const [error, setError] = useState<AppError | null>(null);
  const [saving, setSaving] = useState(false);
  const help = custom ? "" : valueHelp(name);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (saving) {
      return;
    }
    // take() clears the field at once. The value lives only in this
    // function until the call returns.
    const value = field.take();
    const p = valueProblem(value, !!custom);
    setProblem(p);
    setError(null);
    if (p) {
      return;
    }
    setSaving(true);
    const r = await attempt(SecretService.Set(scope, name, value));
    setSaving(false);
    if (r.error) {
      setError(r.error);
      return;
    }
    onDone();
  };

  return (
    <Modal
      title={custom ? "Change the value" : "Set the API key"}
      onClose={onClose}
      testId="set-secret"
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" form={`${ids}-form`} className="btn primary" disabled={!field.filled || saving}>
            {saving ? "Saving…" : "Save"}
          </button>
        </>
      }
    >
      <form id={`${ids}-form`} className="secrets-form" onSubmit={(e) => void submit(e)}>
        <p>
          {custom ? "Custom secret" : "Service"} <strong><Untrusted value={name} max={128} /></strong>
        </p>
        {fixedScope ? (
          <p className="muted">
            Scope: <Untrusted value={scopeLabel(scope)} max={128} />
          </p>
        ) : (
          <div className="field">
            <label htmlFor={`${ids}-scope`}>Scope</label>
            <select id={`${ids}-scope`} className="input" value={scope} onChange={(e) => setScope(e.target.value)}>
              {scopes.map((s) => (
                <option key={s} value={s}>
                  {scopeLabel(s)}
                </option>
              ))}
            </select>
            <span className="help">A secret of one sandbox takes the place of the secret for all sandboxes in that sandbox.</span>
          </div>
        )}
        <div className="field">
          <label htmlFor={`${ids}-value`}>{custom ? "Value" : "API key"}</label>
          <SecretField id={`${ids}-value`} field={field} autoFocus testId="secret-value" describedBy={`${ids}-help`} />
          <span className="help" id={`${ids}-help`}>
            {help || "Sandpit keeps the value in the keychain of this computer. A sandbox gets only a placeholder."}
          </span>
        </div>
        {problem ? (
          <p className="secrets-problem" role="alert">
            {problem}
          </p>
        ) : null}
        <ErrorNote error={error} title="Cannot set the secret" />
      </form>
    </Modal>
  );
}

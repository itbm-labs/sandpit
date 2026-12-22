// The "Add custom secret" dialog: a name, the one host that gets the
// value, the guest variables, an optional placeholder prefix, and the
// value. The value goes from the password field straight to
// SecretService.SetCustom, and the field is empty before the call starts.

import { type FormEvent, useId, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Modal } from "../../components/Modal.tsx";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { SecretService } from "../../lib/services.ts";
import { type CustomForm, customProblem, customSpec, DefaultPrefix, scopeLabel, valueProblem } from "./model.ts";
import { SecretField, useSecretField } from "./SecretField.tsx";

export interface CustomSecretDialogProps {
  scopes: readonly string[];
  /** serviceNames are the names of the built-in services, which a custom secret cannot use. */
  serviceNames: readonly string[];
  onClose: () => void;
  onDone: () => void;
}

export function CustomSecretDialog({ scopes, serviceNames, onClose, onDone }: CustomSecretDialogProps) {
  const ids = useId();
  const field = useSecretField();
  const [form, setForm] = useState<CustomForm>({ name: "", host: "", env: "", prefix: "" });
  const [scope, setScope] = useState(scopes[0] ?? "global");
  const [touched, setTouched] = useState(false);
  const [valueError, setValueError] = useState("");
  const [error, setError] = useState<AppError | null>(null);
  const [saving, setSaving] = useState(false);
  const problem = customProblem(form, serviceNames);
  const set = (k: keyof CustomForm) => (e: { target: { value: string } }) => {
    setTouched(true);
    setForm((f) => ({ ...f, [k]: e.target.value }));
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (saving || problem) {
      return;
    }
    const value = field.take();
    const p = valueProblem(value, true);
    setValueError(p);
    setError(null);
    if (p) {
      return;
    }
    setSaving(true);
    const r = await attempt(SecretService.SetCustom(scope, form.name.trim(), value, customSpec(form)));
    setSaving(false);
    if (r.error) {
      setError(r.error);
      return;
    }
    onDone();
  };

  return (
    <Modal
      title="Add a custom secret"
      onClose={onClose}
      testId="custom-secret"
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" form={`${ids}-form`} className="btn primary" disabled={!!problem || !field.filled || saving}>
            {saving ? "Saving…" : "Add"}
          </button>
        </>
      }
    >
      <form id={`${ids}-form`} className="secrets-form" onSubmit={(e) => void submit(e)}>
        <p className="muted">
          A custom secret is a value for one host that is not a built-in service. The sandbox gets a placeholder, and the
          gateway puts the value into the requests to that host only.
        </p>
        <div className="field">
          <label htmlFor={`${ids}-name`}>Name</label>
          <input
            id={`${ids}-name`}
            className="input"
            value={form.name}
            onChange={set("name")}
            placeholder="stripe"
            autoComplete="off"
            spellCheck={false}
            maxLength={128}
            data-autofocus
          />
        </div>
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
        <div className="field">
          <label htmlFor={`${ids}-host`}>Host</label>
          <input
            id={`${ids}-host`}
            className="input mono"
            value={form.host}
            onChange={set("host")}
            placeholder="api.stripe.com"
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
            onChange={set("env")}
            placeholder="STRIPE_API_KEY"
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
            onChange={set("prefix")}
            placeholder={DefaultPrefix}
            autoComplete="off"
            spellCheck={false}
            maxLength={32}
          />
          <span className="help">Optional. Use it when a tool checks the start of a key, for example sk_live_.</span>
        </div>
        <div className="field">
          <label htmlFor={`${ids}-value`}>Value</label>
          <SecretField id={`${ids}-value`} field={field} testId="secret-value" />
        </div>
        {touched && problem ? <p className="muted">{problem}</p> : null}
        {valueError ? (
          <p className="secrets-problem" role="alert">
            {valueError}
          </p>
        ) : null}
        <ErrorNote error={error} title="Cannot add the custom secret" />
      </form>
    </Modal>
  );
}

// The dialog that pulls a template from a registry. The screen shows the
// progress of the pull after the daemon starts it.

import { type FormEvent, useId, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Modal } from "../../components/Modal.tsx";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { FeatureBaseTemplates, useFeature } from "../../lib/features.ts";
import { type api, TemplateService } from "../../lib/services.ts";
import { MaxRef, refProblem } from "./model.ts";

export interface PullDialogProps {
  onClose: () => void;
  /** onStarted gets the operation of the pull. */
  onStarted: (op: api.Operation, ref: string) => void;
}

export function PullDialog({ onClose, onStarted }: PullDialogProps) {
  const ids = useId();
  const baseNames = useFeature(FeatureBaseTemplates);
  const [ref, setRef] = useState("");
  const [problem, setProblem] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<AppError | null>(null);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const r = ref.trim();
    const p = refProblem(r);
    setProblem(p);
    if (p || busy) {
      return;
    }
    setBusy(true);
    setError(null);
    const res = await attempt(TemplateService.Pull(r));
    setBusy(false);
    if (res.error || !res.value) {
      setError(res.error ?? { code: "internal", message: "The daemon did not start the pull.", hint: "" });
      return;
    }
    onStarted(res.value, r);
  };

  return (
    <Modal
      title="Pull a template"
      onClose={onClose}
      testId="pull-dialog"
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" form={`${ids}-form`} className="btn primary" disabled={busy || ref.trim() === ""}>
            {busy ? "Starting…" : "Pull"}
          </button>
        </>
      }
    >
      <form id={`${ids}-form`} className="tpl-form" onSubmit={(e) => void submit(e)}>
        <div className="field">
          <label htmlFor={`${ids}-ref`}>Template</label>
          <input
            id={`${ids}-ref`}
            className="input mono"
            value={ref}
            maxLength={MaxRef}
            onChange={(e) => setRef(e.target.value)}
            placeholder="registry.example.com/team/tools:1"
            autoComplete="off"
            spellCheck={false}
            data-autofocus
            data-testid="pull-ref"
            aria-describedby={`${ids}-help`}
          />
          <p className="help" id={`${ids}-help`}>
            Type a registry reference.
            {baseNames ? (
              <>
                {" "}
                For a base template of Sandpit, type <code>slim</code>, <code>docker</code> or <code>full</code>. You do not pull the templates of the
                agents: Sandpit makes them when you make a sandbox.
              </>
            ) : null}
          </p>
        </div>
        {problem ? (
          <p className="tpl-problem" role="alert">
            {problem}
          </p>
        ) : null}
        <ErrorNote error={error} title="Cannot pull the template" />
      </form>
    </Modal>
  );
}

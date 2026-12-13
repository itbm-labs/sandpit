// The dialog that saves a sandbox as a new template. The daemon writes the
// changes of the sandbox disk on top of its template, and leaves out the
// secrets, the history files and the paths of the form. The screen shows
// the progress of the save after the daemon starts it.

import { type FormEvent, useId, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Modal } from "../../components/Modal.tsx";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { type api, TemplateService } from "../../lib/services.ts";
import { cleanText } from "../../lib/text.ts";
import { canIncludeWorkspace, isRunning, MaxExclude, MaxRef, parseExclude, refProblem, suggestRef } from "./model.ts";

export interface SaveDialogProps {
  sandboxes: readonly api.Sandbox[];
  onClose: () => void;
  /** onStarted gets the operation of the save and the sandbox. */
  onStarted: (op: api.Operation, ref: string, sandbox: api.Sandbox) => void;
}

export function SaveDialog({ sandboxes, onClose, onStarted }: SaveDialogProps) {
  const ids = useId();
  const first = sandboxes[0];
  const [sandboxID, setSandboxID] = useState(first?.id ?? "");
  const [ref, setRef] = useState(first ? suggestRef(first.name) : "");
  const [refEdited, setRefEdited] = useState(false);
  const [stop, setStop] = useState(false);
  const [workspace, setWorkspace] = useState(false);
  const [exclude, setExclude] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<AppError | null>(null);

  const sb = sandboxes.find((s) => s.id === sandboxID) ?? null;
  const running = isRunning(sb);
  const workspaceOK = canIncludeWorkspace(sb);
  const parsed = parseExclude(exclude);
  const problem = !sb
    ? "Select a sandbox."
    : refProblem(ref) || parsed.problem || (running && !stop ? "The sandbox runs. Select “Stop the sandbox first”." : "");

  const choose = (id: string) => {
    setSandboxID(id);
    const next = sandboxes.find((s) => s.id === id);
    if (next && !refEdited) {
      setRef(suggestRef(next.name));
    }
    if (!canIncludeWorkspace(next)) {
      setWorkspace(false);
    }
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (problem || busy || !sb) {
      return;
    }
    const r = ref.trim();
    const req: api.TemplateSave = {
      sandbox: sb.id,
      ref: r,
      stop: running && stop,
      include_workspace: workspaceOK && workspace,
      exclude: parsed.paths,
    };
    setBusy(true);
    setError(null);
    const res = await attempt(TemplateService.Save(req));
    setBusy(false);
    if (res.error || !res.value) {
      setError(res.error ?? { code: "internal", message: "The daemon did not start the save.", hint: "" });
      return;
    }
    onStarted(res.value, r, sb);
  };

  return (
    <Modal
      title="Save a sandbox as a template"
      onClose={onClose}
      testId="save-dialog"
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" form={`${ids}-form`} className="btn primary" disabled={busy || problem !== ""}>
            {busy ? "Starting…" : "Save"}
          </button>
        </>
      }
    >
      <form id={`${ids}-form`} className="tpl-form" onSubmit={(e) => void submit(e)}>
        {sandboxes.length === 0 ? <p className="muted">There are no sandboxes to save.</p> : null}
        <div className="field">
          <label htmlFor={`${ids}-sandbox`}>Sandbox</label>
          <select
            id={`${ids}-sandbox`}
            className="input"
            value={sandboxID}
            onChange={(e) => choose(e.target.value)}
            disabled={sandboxes.length === 0}
            data-autofocus
            data-testid="save-sandbox"
          >
            {sandboxes.map((s) => (
              <option key={s.id} value={s.id}>
                {cleanText(s.name, 128)}
              </option>
            ))}
          </select>
        </div>
        <div className="field">
          <label htmlFor={`${ids}-ref`}>Template name</label>
          <input
            id={`${ids}-ref`}
            className="input mono"
            value={ref}
            maxLength={MaxRef}
            onChange={(e) => {
              setRef(e.target.value);
              setRefEdited(true);
            }}
            placeholder="my-template:1"
            autoComplete="off"
            spellCheck={false}
            data-testid="save-ref"
          />
        </div>
        {running ? (
          <label className="tpl-check">
            <input type="checkbox" checked={stop} onChange={(e) => setStop(e.target.checked)} data-testid="save-stop" /> Stop the sandbox
            first
            <span className="help"> The sandbox starts again after the save.</span>
          </label>
        ) : null}
        <label className="tpl-check">
          <input
            type="checkbox"
            checked={workspace}
            onChange={(e) => setWorkspace(e.target.checked)}
            disabled={!workspaceOK}
            data-testid="save-workspace"
          />{" "}
          Also save the workspace
          <span className="help">
            {workspaceOK ? " The workspace is on the sandbox disk." : " Only a sandbox in mountless or clone mode has its workspace on its disk."}
          </span>
        </label>
        <div className="field">
          <label htmlFor={`${ids}-exclude`}>Paths to leave out</label>
          <textarea
            id={`${ids}-exclude`}
            className="input mono"
            rows={3}
            value={exclude}
            onChange={(e) => setExclude(e.target.value)}
            placeholder="~/.cache"
            spellCheck={false}
            data-testid="save-exclude"
          />
          <p className="help">
            Write one guest path on each line, at most {MaxExclude}. Sandpit always leaves out the secrets and the history files.
          </p>
        </div>
        {problem && sandboxes.length > 0 ? (
          <p className="tpl-problem" role="alert">
            {problem}
          </p>
        ) : null}
        <ErrorNote error={error} title="Cannot save the sandbox" />
      </form>
    </Modal>
  );
}

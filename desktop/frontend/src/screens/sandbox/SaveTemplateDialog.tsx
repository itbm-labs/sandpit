// The "Save as template" dialog: it saves the changes of a sandbox as a
// new template (TemplateService.Save). The save is an operation; the
// screen waits for its end.

import { useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Modal } from "../../components/Modal.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { type AppError, Codes } from "../../lib/errors.ts";
import { type api, TemplateService } from "../../lib/services.ts";
import { hasUnsafe } from "../../lib/text.ts";
import { canSaveWorkspace, isRunning, RefPattern } from "./model.ts";

/** MaxExcludes is the most paths that a save can leave out (TemplateSave.exclude). */
export const MaxExcludes = 64;

export interface SaveTemplateDialogProps {
  sandbox: api.Sandbox;
  onClose: () => void;
  /** onStarted gets the operation of the save and the reference. */
  onStarted: (op: api.Operation, ref: string) => void;
}

/**
 * validExclude tells if p has the form of a path that a save can leave
 * out: a clean absolute guest path that is not "/", or "~/" and a clean
 * relative path. The daemon checks each path again.
 */
function validExclude(p: string): boolean {
  if (hasUnsafe(p)) {
    return false;
  }
  const rest = p.startsWith("~/") ? p.slice(2) : p.startsWith("/") ? p.slice(1) : null;
  if (rest === null || rest === "" || rest.endsWith("/")) {
    return false;
  }
  return rest.split("/").every((part) => part !== "" && part !== "." && part !== "..");
}

/**
 * parseExcludes reads the paths of the exclude field: one path on each
 * line, an absolute guest path or a path that starts with "~/".
 */
export function parseExcludes(text: string): { paths: string[]; error: string } {
  const paths = text
    .split("\n")
    .map((l) => l.trim())
    .filter((l) => l !== "");
  if (paths.length > MaxExcludes) {
    return { paths, error: `Give at most ${MaxExcludes} paths.` };
  }
  for (const p of paths) {
    if (!validExclude(p)) {
      return { paths, error: "Each path must be an absolute path in the sandbox, or start with ~/, for example ~/.cache." };
    }
  }
  return { paths, error: "" };
}

export function SaveTemplateDialog({ sandbox, onClose, onStarted }: SaveTemplateDialogProps) {
  const [ref, setRef] = useState("");
  // The daemon saves a running sandbox only when it can stop it for the
  // save, so the box is on at the start for a running sandbox.
  const [stop, setStop] = useState(() => isRunning(sandbox));
  const [workspace, setWorkspace] = useState(false);
  const [excludes, setExcludes] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<AppError | null>(null);
  const ex = parseExcludes(excludes);
  const refOK = RefPattern.test(ref.trim());
  const withWorkspace = canSaveWorkspace(sandbox);

  const save = async () => {
    if (!refOK || ex.error) {
      return;
    }
    setBusy(true);
    setError(null);
    const req: api.TemplateSave = { sandbox: sandbox.id, ref: ref.trim() };
    if (stop && isRunning(sandbox)) {
      req.stop = true;
    }
    if (withWorkspace && workspace) {
      req.include_workspace = true;
    }
    if (ex.paths.length > 0) {
      req.exclude = ex.paths;
    }
    const r = await attempt(TemplateService.Save(req));
    setBusy(false);
    if (r.error) {
      setError(r.error);
      return;
    }
    if (!r.value?.id) {
      setError({ code: Codes.internal, message: "The daemon did not start the save.", hint: "" });
      return;
    }
    onStarted(r.value, ref.trim());
  };

  return (
    <Modal
      title="Save as template"
      onClose={onClose}
      testId="save-template"
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="button" className="btn primary" onClick={() => void save()} disabled={busy || !refOK || ex.error !== ""}>
            Save
          </button>
        </>
      }
    >
      <form
        className="form"
        onSubmit={(e) => {
          e.preventDefault();
          void save();
        }}
      >
        <p className="muted">
          Sandpit saves the files that the sandbox <Untrusted value={sandbox.name} max={64} /> changed as a new template. New sandboxes can
          start from it.
        </p>
        <div className="field">
          <label htmlFor="save-ref">Template reference</label>
          <input
            id="save-ref"
            className="input mono"
            value={ref}
            onChange={(e) => setRef(e.target.value)}
            placeholder="my-template:1"
            autoComplete="off"
            spellCheck={false}
            data-autofocus
          />
          <span className="help">Use lower-case letters, digits and the characters . _ / : @ -.</span>
        </div>
        {isRunning(sandbox) ? (
          <label className="row">
            <input type="checkbox" checked={stop} onChange={(e) => setStop(e.target.checked)} />
            <span>Stop the sandbox for the save, then start it again</span>
          </label>
        ) : null}
        {isRunning(sandbox) && !stop ? (
          <p className="field-error" data-testid="save-needs-stop">
            The daemon cannot save a running sandbox. Select the box above, or stop the sandbox first.
          </p>
        ) : null}
        {withWorkspace ? (
          <label className="row">
            <input type="checkbox" checked={workspace} onChange={(e) => setWorkspace(e.target.checked)} />
            <span>Also save the workspace</span>
          </label>
        ) : null}
        <div className="field">
          <label htmlFor="save-exclude">Paths to leave out (optional)</label>
          <textarea
            id="save-exclude"
            className="input mono"
            rows={3}
            value={excludes}
            onChange={(e) => setExcludes(e.target.value)}
            placeholder="~/.cache"
            spellCheck={false}
          />
          <span className="help">Write one path in the sandbox on each line: an absolute path, or a path that starts with ~/.</span>
          {ex.error ? <span className="field-error">{ex.error}</span> : null}
        </div>
        <ErrorNote error={error} title="Cannot save the template" />
      </form>
    </Modal>
  );
}

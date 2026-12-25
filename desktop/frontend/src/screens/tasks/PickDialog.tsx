// The dialog "Make a branch": the pick of an attempt. The branch is in the
// repository of the user and has the saved result. The files that the user
// works on do not change.

import { type FormEvent, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Field } from "../../components/Field.tsx";
import { Modal } from "../../components/Modal.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt as call } from "../../lib/call.ts";
import { copyText } from "../../lib/copy.ts";
import type { AppError } from "../../lib/errors.ts";
import { plural } from "../../lib/format.ts";
import { type api, TaskService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { showToast } from "../../lib/toasts.ts";
import { branchProblem } from "../sandboxes/create.ts";

export interface PickDialogProps {
  task: api.Task;
  attempt: api.TaskAttempt;
  onClose: () => void;
}

export function PickDialog({ task, attempt: a, onClose }: PickDialogProps) {
  const [branch, setBranch] = useState(a.branch ?? "");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<AppError | null>(null);
  const [done, setDone] = useState<api.SandboxBranch | null>(null);
  const name = branch.trim();
  const problem = name === "" ? "" : branchProblem(name);
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy || problem) {
      return;
    }
    setBusy(true);
    setError(null);
    const r = await call(TaskService.Pick(task.id, a.number, name));
    setBusy(false);
    setError(r.error ?? null);
    setDone(r.value ?? null);
  };
  const merge = done ? `git merge ${done.branch}` : "";
  return (
    <Modal
      title={done ? "The branch is ready" : `Make a branch from attempt ${a.number}`}
      onClose={onClose}
      testId="pick-dialog"
      footer={
        done ? (
          <button type="button" className="btn primary" onClick={onClose} data-autofocus>
            Close
          </button>
        ) : (
          <>
            <button type="button" className="btn" onClick={onClose}>
              Cancel
            </button>
            <button type="submit" form="pick-form" className="btn primary" disabled={busy || problem !== ""}>
              {busy ? "Making the branch…" : "Make the branch"}
            </button>
          </>
        )
      }
    >
      {done ? (
        <div className="form task-dialog" data-testid="pick-done">
          <p>
            The branch <Untrusted value={done.branch} max={255} className="mono" /> has {plural(done.work.commit_count, "commit", "commits")} with the work of attempt {a.number}. Your files and your current branch did not change.
          </p>
          {(done.work.warnings ?? []).map((w, i) => (
            <p key={i} className="note warn">
              <Untrusted value={w} max={Limits.message} />
            </p>
          ))}
          <p>To get the work into your current branch, run this command in the repository:</p>
          <div className="row">
            <code className="grow wrap-any">{cleanText(merge, 300)}</code>
            <button
              type="button"
              className="btn small"
              onClick={() => (copyText(merge) ? showToast({ kind: "ok", title: "The command is in the clipboard." }) : showToast({ kind: "error", title: "The app cannot write to the clipboard." }))}
            >
              Copy
            </button>
          </div>
        </div>
      ) : (
        <form id="pick-form" className="form task-dialog" noValidate onSubmit={(e) => void submit(e)}>
          <p>
            Sandpit makes a branch in <Untrusted value={task.repository} max={Limits.path} className="mono wrap-any" />. It has the commits of the agent, and one more commit when some files are in no commit. Your files do not change.
          </p>
          <Field id="pick-branch" label="Branch" problem={problem} help="Leave the field empty to use the default name.">
            {(c) => (
              <input
                {...c}
                className="input mono"
                value={branch}
                maxLength={255}
                placeholder={`sandpit/${cleanText(a.sandbox, 64)}`}
                autoComplete="off"
                autoCapitalize="off"
                spellCheck={false}
                onChange={(e) => setBranch(e.target.value)}
              />
            )}
          </Field>
          <ErrorNote error={error} title="Cannot make the branch" />
        </form>
      )}
    </Modal>
  );
}

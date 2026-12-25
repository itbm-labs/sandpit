// The dialogs of the checkpoints: a new checkpoint, the question before a
// restore, and a new sandbox from a checkpoint (a fork). Each dialog sends
// its request itself, so that an error of the daemon, for example a name in
// use, shows beside the fields. The caller then waits for the operation.

import { type ReactNode, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Field } from "../../components/Field.tsx";
import { Modal } from "../../components/Modal.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { type AppError, Codes } from "../../lib/errors.ts";
import { formatTime } from "../../lib/format.ts";
import { nameProblem } from "../../lib/names.ts";
import { type api, AppService, SandboxService } from "../../lib/services.ts";
import { hasUnsafe, Limits } from "../../lib/text.ts";
import { branchProblem } from "../sandboxes/create.ts";
import { allOf, checkpointNameProblem, type Choice, choiceLabels, hasHostFiles, nameOf, partsOf, restoreChoices } from "./checkpoints.ts";
import { isRunning } from "./model.ts";
import "./checkpoints.css";

const noOperation: AppError = { code: Codes.internal, message: "The daemon did not start the operation.", hint: "" };

/** useRequest sends the request of a dialog, and keeps its error for the dialog. */
function useRequest(onStarted: (op: api.Operation) => void) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<AppError | null>(null);
  const send = async (call: () => PromiseLike<api.Operation | null>) => {
    setBusy(true);
    setError(null);
    const r = await attempt(call());
    setBusy(false);
    if (r.value?.id) {
      onStarted(r.value);
    } else {
      setError(r.error ?? noOperation);
    }
  };
  return { busy, error, send };
}

interface FormDialogProps {
  title: string;
  testId: string;
  /** label is the text of the button that sends the request. */
  label: string;
  busy: boolean;
  onClose: () => void;
  onSubmit: () => void;
  /** careful gives the focus to Cancel, so that Enter does not agree by accident. */
  careful?: boolean;
  children: ReactNode;
}

function FormDialog({ title, testId, label, busy, onClose, onSubmit, careful, children }: FormDialogProps) {
  return (
    <Modal
      title={title}
      onClose={onClose}
      testId={testId}
      footer={
        <>
          <button type="button" className="btn" onClick={onClose} data-autofocus={careful || undefined}>
            Cancel
          </button>
          <button type="button" className="btn primary" onClick={onSubmit} disabled={busy} data-testid={`${testId}-ok`}>
            {label}
          </button>
        </>
      }
    >
      <form
        className="form cp-form"
        onSubmit={(e) => {
          e.preventDefault();
          if (!busy) {
            onSubmit();
          }
        }}
      >
        {children}
        <button type="submit" hidden />
      </form>
    </Modal>
  );
}

interface ChoicesProps {
  name: string;
  label: string;
  choices: readonly Choice[];
  value: Choice;
  onChange: (c: Choice) => void;
}

function Choices({ name, label, choices, value, onChange }: ChoicesProps) {
  return (
    <div className="field" role="radiogroup" aria-label={label}>
      <span className="label">{label}</span>
      {choices.map((c) => (
        <label className="check" key={c}>
          <input type="radio" name={name} checked={value === c} onChange={() => onChange(c)} data-testid={`${name}-${c}`} />
          {choiceLabels[c]}
        </label>
      ))}
    </div>
  );
}

export interface NewCheckpointDialogProps {
  sandbox: api.Sandbox;
  checkpoints: readonly api.Checkpoint[];
  onClose: () => void;
  onStarted: (op: api.Operation) => void;
}

export function NewCheckpointDialog({ sandbox: sb, checkpoints, onClose, onStarted }: NewCheckpointDialogProps) {
  const [name, setName] = useState("");
  const [what, setWhat] = useState<Choice>("both");
  const { busy, error, send } = useRequest(onStarted);
  const problem = checkpointNameProblem(name.trim(), checkpoints);
  const files = hasHostFiles(sb);
  const create = () => {
    if (problem) {
      return;
    }
    const req: api.CheckpointCreate = {};
    if (name.trim()) {
      req.name = name.trim();
    }
    // With no parts, a workspace that the daemon cannot copy is only a warning.
    if (files && what !== "both") {
      req.parts = partsOf(what);
    }
    void send(() => SandboxService.CreateCheckpoint(sb.id, req));
  };
  return (
    <FormDialog title="New checkpoint" testId="checkpoint-new" label="Create" busy={busy || problem !== ""} onClose={onClose} onSubmit={create}>
      <ErrorNote error={error} title="Cannot make the checkpoint" />
      <Field id="cp-name" label="Name (optional)" problem={problem} help="A name helps you to find the state later, for example before-refactor.">
        {(c) => <input {...c} className="input" value={name} onChange={(e) => setName(e.target.value)} placeholder="before-refactor" autoComplete="off" autoCapitalize="off" spellCheck={false} data-autofocus />}
      </Field>
      {files ? <Choices name="cp-what" label="What to save" choices={["both", "disk", "workspace"]} value={what} onChange={setWhat} /> : null}
      <p className="muted">
        {isRunning(sb) ? "The sandbox runs on. It cannot write to its disk for a short time while Sandpit copies the last changes. " : ""}
        A checkpoint does not have the memory of the programs, and it does not have the files that Git ignores in the workspace.
      </p>
    </FormDialog>
  );
}

export interface RestoreDialogProps {
  sandbox: api.Sandbox;
  checkpoint: api.Checkpoint;
  /** undo tells that the checkpoint is the state from before a restore. The dialog then puts back all of it. */
  undo?: boolean;
  onClose: () => void;
  onStarted: (op: api.Operation) => void;
  /** onCompare shows what is different, in place of the restore. */
  onCompare?: () => void;
}

export function RestoreDialog({ sandbox: sb, checkpoint: cp, undo = false, onClose, onStarted, onCompare }: RestoreDialogProps) {
  const choices = undo ? [allOf(cp)] : restoreChoices(sb, cp);
  const [what, setWhat] = useState<Choice>(choices[0] ?? "disk");
  const { busy, error, send } = useRequest(onStarted);
  const time = formatTime(cp.created_at);
  const disk = what !== "workspace";
  const files = what !== "disk";
  const mode = String(sb.mode);
  return (
    <FormDialog
      title={undo ? "Undo the last restore?" : `Go back to ${nameOf(cp)}?`}
      testId="checkpoint-restore"
      label={undo ? "Undo the restore" : "Restore"}
      busy={busy || choices.length === 0}
      careful
      onClose={onClose}
      onSubmit={() => void send(() => SandboxService.RestoreCheckpoint(sb.id, cp.id, { parts: partsOf(what) }))}
    >
      <ErrorNote error={error} title="Cannot restore the checkpoint" />
      {choices.length > 1 ? <Choices name="cp-restore" label="What to put back" choices={choices} value={what} onChange={setWhat} /> : null}
      <ul className="cp-effects" data-testid="restore-effects">
        {disk ? (
          <li>
            <strong>Disk:</strong> it goes back to the state of {time}. What the sandbox wrote to its disk after that goes away: installed packages, the files in its home folder, the
            conversation of the agent{mode === "review" ? " and the changes that wait for a review" : mode === "clone" ? " and the work in the clone" : ""}.
            {isRunning(sb) ? " Sandpit stops the sandbox and starts it again, so the agent and the other programs stop." : ""}
          </li>
        ) : null}
        {files ? (
          <li>
            <strong>Workspace:</strong> the files in <Untrusted value={cp.workspace?.path ?? sb.workspace} max={Limits.path} className="mono" /> on this computer go back to the state of {time}. Sandpit
            removes the files that came after it.{" "}
            {String(cp.reason) === "apply"
              ? "The files that the apply changed go back too, also the ones that Git ignores. Your branches and your index do not change."
              : "Your branches, your index and the files that Git ignored do not change."}
          </li>
        ) : null}
      </ul>
      <p className="note info">Sandpit first saves the present state in a new checkpoint. So you can undo this.</p>
      {onCompare ? (
        <p>
          <button type="button" className="link-btn" onClick={onCompare}>
            See what changed after this checkpoint
          </button>
        </p>
      ) : null}
    </FormDialog>
  );
}

export interface UndoApplyDialogProps {
  sandbox: api.Sandbox;
  /** checkpoint is the ID of the checkpoint that the daemon made before the apply. */
  checkpoint: string;
  onClose: () => void;
  onStarted: (op: api.Operation) => void;
}

/** UndoApplyDialog asks before the workspace goes back to the state from before an apply. */
export function UndoApplyDialog({ sandbox: sb, checkpoint, onClose, onStarted }: UndoApplyDialogProps) {
  const { busy, error, send } = useRequest(onStarted);
  return (
    <FormDialog
      title="Undo the apply?"
      testId="undo-apply"
      label="Undo the apply"
      busy={busy}
      careful
      onClose={onClose}
      onSubmit={() => void send(() => SandboxService.RestoreCheckpoint(sb.id, checkpoint, { parts: partsOf("workspace") }))}
    >
      <ErrorNote error={error} title="Cannot undo the apply" />
      <p>
        The files in <Untrusted value={sb.workspace} max={Limits.path} className="mono" /> on this computer go back to the state from before the apply. The changes then wait for a review again.
      </p>
      <p>Your own changes to these files after the apply also go away. Sandpit first saves the present state in a new checkpoint, so you can get them back.</p>
    </FormDialog>
  );
}

/** Place is the workspace of a fork. */
type Place = "worktree" | "folder" | "same";

export interface ForkDialogProps {
  sandbox: api.Sandbox;
  /** checkpoint is the state that the new sandbox starts from, or null for the state of now. */
  checkpoint: api.Checkpoint | null;
  onClose: () => void;
  onStarted: (op: api.Operation) => void;
}

/** folderProblem checks the path of a new folder. The app and the daemon check it fully. */
function folderProblem(path: string): string {
  if (path === "") {
    return "Select a new folder or an empty folder.";
  }
  return hasUnsafe(path) || path.length > 4096 ? "This is not a valid path." : "";
}

export function ForkDialog({ sandbox: sb, checkpoint: cp, onClose, onStarted }: ForkDialogProps) {
  const mode = String(sb.mode);
  const files = hasHostFiles(sb);
  // A copy with no commit is of a folder that is not in a Git repository.
  const git = !cp?.workspace || !!cp.workspace.head;
  const [name, setName] = useState("");
  const [place, setPlace] = useState<Place>(mode === "review" ? "same" : git ? "worktree" : "folder");
  const [branch, setBranch] = useState<string | null>(null);
  const [folder, setFolder] = useState("");
  const [start, setStart] = useState(true);
  const [tried, setTried] = useState(false);
  const [pickError, setPickError] = useState<AppError | null>(null);
  const { busy, error, send } = useRequest(onStarted);

  const wanted = name.trim();
  const standard = `${sb.name.replace(/-fork$/, "")}-fork`;
  // The branch has the name of the sandbox until the user changes it.
  const newBranch = (branch ?? (wanted || standard)).trim();
  const badName = nameProblem(wanted);
  const badBranch = files && place === "worktree" ? (newBranch === "" ? "Give the name of a new branch." : branchProblem(newBranch)) : "";
  const badFolder = files && place === "folder" ? folderProblem(folder.trim()) : "";

  const create = () => {
    setTried(true);
    if (badName || badBranch || badFolder) {
      return;
    }
    const req: api.SandboxFork = { start };
    if (wanted) {
      req.name = wanted;
    }
    if (cp) {
      req.checkpoint = cp.id;
    }
    if (files && place === "worktree") {
      req.worktree = newBranch;
    } else if (files && place === "folder") {
      req.workspace = folder.trim();
    }
    void send(() => SandboxService.Fork(sb.id, req));
  };
  const pick = async () => {
    const r = await attempt(AppService.PickFolder("Select an empty folder for the new sandbox"));
    setPickError(r.error ?? null);
    if (r.value) {
      setFolder(r.value);
    }
  };
  const option = (p: Place, label: string, about: string, more?: ReactNode) => (
    <>
      <label className="check">
        <input type="radio" name="fork-place" checked={place === p} onChange={() => setPlace(p)} data-testid={`fork-${p}`} />
        <span>
          {label}
          <span className="muted cp-about">{about}</span>
        </span>
      </label>
      {place === p && more ? <div className="cp-more">{more}</div> : null}
    </>
  );

  return (
    <FormDialog title="New sandbox from this state" testId="fork-dialog" label="Create" busy={busy || badName !== ""} onClose={onClose} onSubmit={create}>
      <ErrorNote error={error ?? pickError} title={error ? "Cannot make the sandbox" : "Cannot select the folder"} />
      <p>
        The new sandbox gets a copy of the disk of <Untrusted value={sb.name} max={64} />{" "}
        {cp ? (
          <>
            from the checkpoint <strong>{nameOf(cp)}</strong>
          </>
        ) : (
          "as it is now"
        )}
        , with the same agent, rules and settings. The two sandboxes are then independent.
      </p>
      <Field id="fork-name" label="Name (optional)" problem={badName}>
        {(c) => <input {...c} className="input" value={name} onChange={(e) => setName(e.target.value)} placeholder={standard} autoComplete="off" autoCapitalize="off" spellCheck={false} data-autofocus />}
      </Field>
      {files ? (
        <div className="field cp-places" role="radiogroup" aria-label="Workspace of the new sandbox">
          <span className="label">Workspace of the new sandbox</span>
          {option(
            "worktree",
            "A new Git worktree",
            "Its own folder with a new branch of your repository, and a copy of the files.",
            <Field id="fork-branch" label="New branch" problem={badBranch}>
              {(c) => <input {...c} className="input mono" value={branch ?? (wanted || standard)} onChange={(e) => setBranch(e.target.value)} autoComplete="off" autoCapitalize="off" spellCheck={false} />}
            </Field>,
          )}
          {option(
            "folder",
            "A new folder",
            "A copy of the files, with no Git repository.",
            <Field id="fork-folder" label="Folder" problem={tried ? badFolder : ""} help="A folder that does not exist, or an empty folder.">
              {(c) => (
                <div className="row">
                  <input {...c} className="input mono grow" value={folder} onChange={(e) => setFolder(e.target.value)} placeholder="~/src/my-copy" autoComplete="off" autoCapitalize="off" spellCheck={false} />
                  <button type="button" className="btn" onClick={() => void pick()}>
                    Select…
                  </button>
                </div>
              )}
            </Field>,
          )}
          {option(
            "same",
            "The same folder",
            mode === "review" ? "The folder is read-only for the two sandboxes, and each one has its own changes." : "The two agents work on the same files.",
            mode === "review" ? null : <p className="field-warn">Each agent can overwrite the changes of the other one.</p>,
          )}
        </div>
      ) : (
        <p className="muted">{mode === "clone" ? "The new sandbox gets its own copy of the clone." : "The new sandbox gets its own copy of the working folder."}</p>
      )}
      <label className="check">
        <input type="checkbox" checked={start} onChange={(e) => setStart(e.target.checked)} data-testid="fork-start" />
        Start the new sandbox
      </label>
      <p className="muted">The new sandbox does not get the published ports, the data of the kits, the checkpoints, and the secrets that only the first sandbox has.</p>
    </FormDialog>
  );
}

// The dialogs of the Kits screen: pull a kit, build a kit with the CLI, and
// inspect a composition of kits. A kit argument or a build argument can
// be private: an error never shows its value, and a dialog forgets the
// values when it closes.

import { type FormEvent, useId, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Modal } from "../../components/Modal.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { kitRefProblem, MaxKitRef, parseKitBuildArgs, parseKitLines } from "../../lib/kits.ts";
import { type api, AppService, type BuildRequest, KitService } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { MaxRef, refProblem } from "../templates/model.ts";

export interface KitPullDialogProps {
  onClose: () => void;
  /** onStarted gets the operation of the pull. */
  onStarted: (op: api.Operation, ref: string) => void;
}

/** KitPullDialog pulls a kit from a registry. */
export function KitPullDialog({ onClose, onStarted }: KitPullDialogProps) {
  const ids = useId();
  const [ref, setRef] = useState("");
  const [problem, setProblem] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<AppError | null>(null);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const r = ref.trim();
    const p = kitRefProblem(r);
    setProblem(p);
    if (p || busy) {
      return;
    }
    setBusy(true);
    setError(null);
    const res = await attempt(KitService.Pull(r));
    setBusy(false);
    if (res.error || !res.value) {
      setError(res.error ?? { code: "internal", message: "The daemon did not start the pull.", hint: "" });
      return;
    }
    onStarted(res.value, r);
  };

  return (
    <Modal
      title="Pull a kit"
      onClose={onClose}
      testId="kit-pull-dialog"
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
          <label htmlFor={`${ids}-ref`}>Kit</label>
          <input
            id={`${ids}-ref`}
            className="input mono"
            value={ref}
            maxLength={MaxKitRef}
            onChange={(e) => setRef(e.target.value)}
            placeholder="ghcr.io/acme/kits/node-tools:1"
            autoComplete="off"
            spellCheck={false}
            data-autofocus
            data-testid="kit-pull-ref"
            aria-describedby={`${ids}-help`}
          />
          <p className="help" id={`${ids}-help`}>
            Type a registry reference of a kit. A pull does not give permissions: a sandbox with the kit asks for its permissions first.
          </p>
        </div>
        {problem ? (
          <p className="tpl-problem" role="alert">
            {problem}
          </p>
        ) : null}
        <ErrorNote error={error} title="Cannot pull the kit" />
      </form>
    </Modal>
  );
}

export interface KitBuildDialogProps {
  onClose: () => void;
  /**
   * onStarted gets the ID of the build, and the request as the build list
   * keeps it: with the names of the build arguments only.
   */
  onStarted: (id: string, req: BuildRequest) => void;
}

/** KitBuildDialog starts "sandpit kit build" on a kit folder or a kit descriptor file. */
export function KitBuildDialog({ onClose, onStarted }: KitBuildDialogProps) {
  const ids = useId();
  const [folder, setFolder] = useState("");
  const [tag, setTag] = useState("");
  const [args, setArgs] = useState("");
  const [noCache, setNoCache] = useState(false);
  const [busy, setBusy] = useState(false);
  const [picking, setPicking] = useState(false);
  const [error, setError] = useState<AppError | null>(null);

  const parsed = parseKitBuildArgs(args);
  const tagText = tag.trim();
  const problem = folder === "" ? "Select a kit folder or a kit descriptor file." : tagText !== "" ? refProblem(tagText) || parsed.problem : parsed.problem;

  const pick = async (file: boolean) => {
    setPicking(true);
    const r = await attempt(file ? AppService.PickFile("Select the kit descriptor file") : AppService.PickFolder("Select the kit folder"));
    setPicking(false);
    if (r.error) {
      setError(r.error);
      return;
    }
    if (r.value) {
      setFolder(r.value);
    }
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (problem || busy) {
      return;
    }
    setBusy(true);
    setError(null);
    const r = await attempt(KitService.Build({ folder, tag: tagText, build_args: parsed.args, no_cache: noCache }));
    setBusy(false);
    if (r.error || !r.value) {
      setError(r.error ?? { code: "internal", message: "The build did not start.", hint: "" });
      return;
    }
    // The list keeps only the names of the build arguments.
    const names = parsed.args.map((a) => a.slice(0, a.indexOf("=")));
    onStarted(r.value, { context: folder, dockerfile: "", tag: tagText, build_args: names, official: "" });
  };

  return (
    <Modal
      title="Build a kit"
      onClose={onClose}
      testId="kit-build-dialog"
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" form={`${ids}-form`} className="btn primary" disabled={busy || picking || problem !== ""}>
            {busy ? "Starting…" : "Build"}
          </button>
        </>
      }
    >
      <form id={`${ids}-form`} className="tpl-form" onSubmit={(e) => void submit(e)}>
        <p className="muted">A kit build runs “sandpit kit build” on this computer. The build runs in a builder sandbox.</p>
        <div className="field">
          <span className="tpl-label">Kit folder</span>
          <div className="row">
            <button type="button" className="btn" onClick={() => void pick(false)} disabled={picking} data-testid="kit-build-pick-folder" data-autofocus>
              Select a folder…
            </button>
            <button type="button" className="btn" onClick={() => void pick(true)} disabled={picking} data-testid="kit-build-pick-file">
              Select a descriptor file…
            </button>
            <span className="mono tpl-path" data-testid="kit-build-folder">
              <Untrusted value={folder} max={Limits.path} empty="No folder" />
            </span>
          </div>
        </div>
        <div className="field">
          <label htmlFor={`${ids}-tag`}>Kit name (optional)</label>
          <input
            id={`${ids}-tag`}
            className="input mono"
            value={tag}
            maxLength={MaxRef}
            onChange={(e) => setTag(e.target.value)}
            placeholder="my-kit:1"
            autoComplete="off"
            spellCheck={false}
            data-testid="kit-build-tag"
          />
          <p className="help">Leave it empty to let the CLI make a name from the content of the folder.</p>
        </div>
        <div className="field">
          <label htmlFor={`${ids}-args`}>Build arguments</label>
          <textarea
            id={`${ids}-args`}
            className="input mono"
            rows={3}
            value={args}
            onChange={(e) => setArgs(e.target.value)}
            placeholder="NAME=VALUE"
            spellCheck={false}
            autoComplete="off"
            data-testid="kit-build-args"
          />
          <p className="help">Write one NAME=VALUE on each line. The app does not keep the values after the build starts.</p>
        </div>
        <label className="tpl-check">
          <input type="checkbox" checked={noCache} onChange={(e) => setNoCache(e.target.checked)} data-testid="kit-build-no-cache" /> Build again, also
          when the kit store has the kit of an earlier build
        </label>
        {problem && (folder !== "" || tag !== "" || args !== "") ? (
          <p className="tpl-problem" role="alert">
            {problem}
          </p>
        ) : null}
        <ErrorNote error={error} title="Cannot build the kit" />
      </form>
    </Modal>
  );
}

export interface KitInspectDialogProps {
  /** initial is the text of the kit lines when the dialog opens. */
  initial: string;
  onClose: () => void;
  /** onInspect gets the kits of the composition. */
  onInspect: (kits: api.KitRefArgs[]) => void;
}

/** KitInspectDialog asks for the kits of a composition, one REF[,NAME=VALUE...] on each line. */
export function KitInspectDialog({ initial, onClose, onInspect }: KitInspectDialogProps) {
  const ids = useId();
  const [text, setText] = useState(initial);
  const [problem, setProblem] = useState("");

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const r = parseKitLines(text);
    setProblem(r.problem);
    if (!r.problem) {
      onInspect(r.kits);
    }
  };

  return (
    <Modal
      title="Inspect kits"
      onClose={onClose}
      testId="kit-inspect-dialog"
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" form={`${ids}-form`} className="btn primary" disabled={text.trim() === ""}>
            Inspect
          </button>
        </>
      }
    >
      <form id={`${ids}-form`} className="tpl-form" onSubmit={submit}>
        <div className="field">
          <label htmlFor={`${ids}-kits`}>Kits</label>
          <textarea
            id={`${ids}-kits`}
            className="input mono"
            rows={4}
            value={text}
            onChange={(e) => setText(e.target.value)}
            placeholder={"ghcr.io/acme/kits/node-tools:1\nghcr.io/acme/kits/docker:2,VERSION=27"}
            spellCheck={false}
            autoComplete="off"
            data-autofocus
            data-testid="kit-inspect-input"
            aria-describedby={`${ids}-help`}
          />
          <p className="help" id={`${ids}-help`}>
            Write one kit on each line: the workload kit first, then the mixin kits. Add the arguments of a kit after its reference, as
            REF,NAME=VALUE. The daemon gets a kit that is not in the kit store from its registry, and does not store it.
          </p>
        </div>
        {problem ? (
          <p className="tpl-problem" role="alert">
            {problem}
          </p>
        ) : null}
      </form>
    </Modal>
  );
}

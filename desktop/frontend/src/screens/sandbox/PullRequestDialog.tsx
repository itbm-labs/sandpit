// The dialog for a pull request with the work of a sandbox. It has three
// steps: the names, the preview, and the result. The app runs "sandpit pr"
// for the work, so the rules for the remote, the credentials and the push
// are the same as in the terminal.
//
// The first step makes the branch in the repository of the user and pushes
// nothing. Before the push, the app asks the user in a native dialog, and it
// pushes only the commit that the preview shows, and only to its remote.
//
// The commits, the paths and the texts come from the sandbox: they show only
// as cleaned text, and the user can change the title and the text.

import { type FormEvent, useEffect, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Field } from "../../components/Field.tsx";
import { Modal } from "../../components/Modal.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { plural } from "../../lib/format.ts";
import { AppService, type PullRequestPreview, type PullRequestResult, SandboxService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { showError, showToast } from "../../lib/toasts.ts";
import { branchProblem } from "../sandboxes/create.ts";
import { kindOf } from "./review.ts";
import "./pullrequest.css";

/** MaxTitle and MaxText are the longest texts of a pull request that the app takes. */
const MaxTitle = 500;
const MaxText = 64 << 10;

/** MaxRows is the number of commits and of files that the dialog shows. */
const MaxRows = 200;

export interface PullRequestDialogProps {
  sandbox: { id: string; name: string };
  /** saved tells that the sandbox is of an attempt, which can have a saved result. */
  saved?: boolean;
  onClose: () => void;
}

export function PullRequestDialog({ sandbox, saved = false, onClose }: PullRequestDialogProps) {
  const [branch, setBranch] = useState("");
  const [base, setBase] = useState("");
  const [message, setMessage] = useState("");
  const [from, setFrom] = useState(saved ? "result" : "");
  const [preview, setPreview] = useState<PullRequestPreview | null>(null);
  const [title, setTitle] = useState("");
  const [body, setBody] = useState("");
  const [draft, setDraft] = useState(false);
  const [tried, setTried] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<AppError | null>(null);
  const [result, setResult] = useState<PullRequestResult | null>(null);
  // The push goes on when the user closes the dialog. A message then tells its end.
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);
  const name = cleanText(sandbox.name, 64);
  const badBranch = branch.trim() === "" ? "" : branchProblem(branch.trim());
  const badBase = base.trim() === "" ? "" : branchProblem(base.trim());
  const badTitle = title.trim() === "" ? "Type a title that tells what the changes do." : "";

  const prepare = async (e: FormEvent) => {
    e.preventDefault();
    if (busy || badBranch || badBase) {
      return;
    }
    setBusy(true);
    setError(null);
    const r = await attempt(SandboxService.PreparePullRequest(sandbox.id, { branch: branch.trim(), base: base.trim(), message: from === "result" ? "" : message.trim(), from }));
    setBusy(false);
    if (r.error || !r.value) {
      setError(r.error ?? null);
      return;
    }
    const p = r.value;
    setPreview(p);
    setTried(false);
    setTitle(p.title_is_default ? "" : cleanText(p.title, MaxTitle));
    setBody(cleanText(p.body, { max: MaxText, multiline: true }));
  };
  const push = async (e: FormEvent) => {
    e.preventDefault();
    setTried(true);
    if (busy || !preview || preview.problem || badTitle) {
      return;
    }
    setBusy(true);
    setError(null);
    const r = await attempt(SandboxService.OpenPullRequest(preview.id, { title: title.trim(), body, draft }));
    if (!live.current) {
      if (r.error) {
        showError("Cannot open the pull request", r.error);
      } else if (r.value?.pushed) {
        const { opened, url, note } = r.value;
        showToast({ kind: "ok", title: doneTitle(r.value), message: note || `The branch is ${preview.branch}.`, action: url ? { label: opened ? "Open the page" : "Open the pull request…", run: () => void openURL(url) } : undefined });
      }
      return;
    }
    setBusy(false);
    if (r.error) {
      setError(r.error);
    } else if (r.value?.pushed) {
      setResult(r.value);
    }
  };
  const openURL = async (url: string) => {
    const r = await attempt(AppService.OpenURL(url));
    if (r.error) {
      showError("Cannot open the page", r.error);
    }
  };

  const back = () => {
    setPreview(null);
    setError(null);
  };
  return (
    <Modal
      key={result ? "result" : preview ? "preview" : "names"}
      title={result ? doneTitle(result) : `Pull request from ${name}`}
      onClose={onClose}
      beside={preview && !result ? "never" : undefined}
      wide={!!preview && !result}
      testId="pull-request"
      footer={
        result ? (
          <>
            <button type="button" className="btn" onClick={onClose}>
              Close
            </button>
            {result.url ? (
              <button type="button" className="btn primary" onClick={() => void openURL(result.url ?? "")} data-autofocus>
                {result.opened ? "Open the page" : "Open the page for a new pull request"}
              </button>
            ) : null}
          </>
        ) : preview ? (
          <>
            <button type="button" className="btn" onClick={back} disabled={busy}>
              Back
            </button>
            <button type="submit" form="pr-text" className="btn primary" disabled={busy || !!preview.problem}>
              {busy ? "Waiting for the push…" : "Push and open…"}
            </button>
          </>
        ) : (
          <>
            <button type="button" className="btn" onClick={onClose}>
              Cancel
            </button>
            <button type="submit" form="pr-names" className="btn primary" disabled={busy || badBranch !== "" || badBase !== ""}>
              {busy ? "Reading the work…" : "Show the changes"}
            </button>
          </>
        )
      }
    >
      {result ? (
        <Done result={result} preview={preview} />
      ) : preview ? (
        <form id="pr-text" className="form pr-form" noValidate onSubmit={(e) => void push(e)}>
          <Preview p={preview} />
          <Field id="pr-title" label="Title" problem={tried ? badTitle : ""} help={preview.title_is_default ? "The agent made no commit, so there is no title yet." : undefined}>
            {(c) => <input {...c} className="input" value={title} maxLength={MaxTitle} autoComplete="off" onChange={(e) => setTitle(e.target.value)} data-autofocus />}
          </Field>
          <Field id="pr-body" label="Text (optional)" help="Read the text before you push: it can come from the agent.">
            {(c) => <textarea {...c} className="input" rows={4} value={body} maxLength={MaxText} onChange={(e) => setBody(e.target.value)} />}
          </Field>
          <label className="check">
            <input type="checkbox" checked={draft} onChange={(e) => setDraft(e.target.checked)} />
            Open it as a draft
          </label>
          <ErrorNote error={error} title="Cannot open the pull request" />
        </form>
      ) : (
        <form id="pr-names" className="form pr-form" noValidate onSubmit={(e) => void prepare(e)}>
          <p>Sandpit makes a branch in your repository from the work of the sandbox. Then you see the commits and the changes. Sandpit pushes nothing before you agree.</p>
          <Field id="pr-branch" label="Branch" problem={badBranch} help="Leave the field empty to use the default name.">
            {(c) => (
              <input {...c} className="input mono" value={branch} maxLength={255} placeholder={`sandpit/${name}`} autoComplete="off" autoCapitalize="off" spellCheck={false} onChange={(e) => setBranch(e.target.value)} />
            )}
          </Field>
          <Field id="pr-base" label="Base branch" problem={badBase} help="The branch that gets the changes. Leave the field empty to use the default branch of the remote.">
            {(c) => <input {...c} className="input mono" value={base} maxLength={255} placeholder="main" autoComplete="off" autoCapitalize="off" spellCheck={false} onChange={(e) => setBase(e.target.value)} />}
          </Field>
          {saved ? (
            <Field
              id="pr-from"
              label="Work"
              help={
                from === "result"
                  ? "The result that Sandpit saved when the agent ended, before the check."
                  : "The files that the sandbox has now, also the ones that the check made. Use this when the agent did more work after its end."
              }
            >
              {(c) => (
                <select {...c} className="input" value={from} onChange={(e) => setFrom(e.target.value)}>
                  <option value="result">The saved result of the attempt</option>
                  <option value="sandbox">The files of the sandbox now</option>
                </select>
              )}
            </Field>
          ) : null}
          {from === "result" ? null : (
            <Field id="pr-message" label="Commit message (optional)" help="For the commit that Sandpit makes when some files are in no commit.">
              {(c) => <input {...c} className="input" value={message} maxLength={MaxTitle} autoComplete="off" onChange={(e) => setMessage(e.target.value)} />}
            </Field>
          )}
          <ErrorNote error={error} title="Cannot prepare the pull request" />
        </form>
      )}
    </Modal>
  );
}

function doneTitle(r: PullRequestResult): string {
  return r.opened ? "The pull request is open" : "The branch is on the remote";
}

function Preview({ p }: { p: PullRequestPreview }) {
  return (
    <>
      <dl className="details" data-testid="pr-facts">
        <dt>Repository</dt>
        <dd>
          <Untrusted value={p.repository} max={Limits.path} className="mono wrap-any" />
        </dd>
        <dt>Branch</dt>
        <dd>
          <Untrusted value={p.branch} max={255} className="mono wrap-any" />
          {p.base ? (
            <>
              {" "}
              into <Untrusted value={p.base} max={255} className="mono wrap-any" />
            </>
          ) : null}
        </dd>
        {p.remote ? (
          <>
            <dt>Push to</dt>
            <dd>
              <Untrusted value={p.remote} max={255} /> (<Untrusted value={p.remote_url} max={Limits.path} className="mono wrap-any" />)
            </dd>
          </>
        ) : null}
        {p.target_url ? (
          <>
            <dt>Pull request in</dt>
            <dd>
              <Untrusted value={p.target} max={255} /> (<Untrusted value={p.target_url} max={Limits.path} className="mono wrap-any" />)
            </dd>
          </>
        ) : null}
      </dl>
      {p.problem ? (
        <div className="note error" role="alert" data-testid="pr-problem">
          <div>
            <p>
              <strong>Sandpit cannot push this branch: </strong>
              <Untrusted value={p.problem} max={Limits.message} />
            </p>
            {p.problem_hint ? (
              <p className="hint">
                <Untrusted value={p.problem_hint} max={Limits.message} />
              </p>
            ) : null}
            <p className="hint">The branch is in your repository, so you can also push it yourself.</p>
          </div>
        </div>
      ) : null}
      {(p.warnings ?? []).slice(0, 20).map((w, i) => (
        <p key={i} className="note warn" data-testid="pr-warning">
          <Untrusted value={w} max={Limits.message} />
        </p>
      ))}
      <section aria-labelledby="pr-commits">
        <h3 id="pr-commits" className="pr-head">
          {plural(p.commit_count, "commit", "commits")}
        </h3>
        <ul className="pr-list" data-testid="pr-commits">
          {(p.commits ?? []).slice(0, MaxRows).map((c) => (
            <li key={c.id}>
              <span className="mono muted">{cleanText(c.id, 64).slice(0, 10)}</span>
              <span className="grow">
                <Untrusted value={c.subject} max={200} />
              </span>
              {c.local ? (
                <span className="badge warn" title="This commit is not from the sandbox. The remote does not have it, so the push publishes it too.">
                  Your commit
                </span>
              ) : (
                <span className="muted">
                  <Untrusted value={c.author} max={64} />
                </span>
              )}
            </li>
          ))}
        </ul>
        <More n={p.commit_count - Math.min(MaxRows, p.commits?.length ?? 0)} one="commit" many="commits" />
      </section>
      <section aria-labelledby="pr-files">
        <h3 id="pr-files" className="pr-head">
          {plural(p.file_count, "changed file", "changed files")} <span className="add-count">+{p.lines_added}</span> <span className="del-count">-{p.lines_deleted}</span>
        </h3>
        <ul className="pr-list" data-testid="pr-files">
          {(p.files ?? []).slice(0, MaxRows).map((f, i) => {
            const k = kindOf({ kind: f.change as never });
            return (
              <li key={i}>
                <span className={`badge ${k.style}`}>{k.label}</span>
                <span className="grow">
                  <Untrusted value={f.path} max={Limits.path} className="mono wrap-any" />
                </span>
                {f.binary ? (
                  <span className="muted">binary</span>
                ) : (
                  <span>
                    <span className="add-count">+{f.lines_added}</span> <span className="del-count">-{f.lines_deleted}</span>
                  </span>
                )}
              </li>
            );
          })}
        </ul>
        <More n={p.file_count - Math.min(MaxRows, p.files?.length ?? 0)} one="file" many="files" />
      </section>
    </>
  );
}

function More({ n, one, many }: { n: number; one: string; many: string }) {
  return n > 0 ? <p className="muted">{plural(n, one, many)} not shown.</p> : null;
}

function Done({ result, preview }: { result: PullRequestResult; preview: PullRequestPreview | null }) {
  return (
    <div className="form pr-form" data-testid="pr-done">
      <p>
        {preview ? (
          <>
            Sandpit pushed the branch <Untrusted value={preview.branch} max={255} className="mono" /> to <Untrusted value={preview.remote} max={255} />.
          </>
        ) : null}
        {result.opened ? "" : " It did not open the pull request."}
      </p>
      {result.note ? (
        <p className="note info">
          <Untrusted value={result.note} max={Limits.message} />
        </p>
      ) : null}
      {result.url ? (
        <p>
          <Untrusted value={result.url} max={Limits.path} className="mono wrap-any" />
        </p>
      ) : null}
    </div>
  );
}

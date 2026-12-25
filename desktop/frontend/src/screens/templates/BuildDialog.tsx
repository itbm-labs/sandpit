// The dialog that starts a template build with the CLI. A build makes an
// official agent template, or a template from a build folder with a
// Dockerfile. The folder and the Dockerfile come from native dialogs:
// AppService checks each path again, and the CLI gets them as options.

import { type FormEvent, useId, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Modal } from "../../components/Modal.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { AppService, type BuildRequest, TemplateService } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { DefaultOfficialTemplate, MaxRef, OfficialTemplates, parseBuildArgs, refProblem, suggestTag } from "./model.ts";

export interface BuildDialogProps {
  onClose: () => void;
  /** onStarted gets the ID of the build. */
  onStarted: (id: string, req: BuildRequest) => void;
}

type Source = "official" | "folder";

export function BuildDialog({ onClose, onStarted }: BuildDialogProps) {
  const ids = useId();
  const [source, setSource] = useState<Source>("official");
  const [official, setOfficial] = useState<string>(DefaultOfficialTemplate);
  const [context, setContext] = useState("");
  const [dockerfile, setDockerfile] = useState("");
  const [tag, setTag] = useState("");
  const [args, setArgs] = useState("");
  const [busy, setBusy] = useState(false);
  const [picking, setPicking] = useState(false);
  const [error, setError] = useState<AppError | null>(null);

  const parsed = parseBuildArgs(args);
  const tagText = tag.trim();
  const tagProblem = source === "folder" || tagText !== "" ? refProblem(tagText) : "";
  const problem =
    source === "folder" && context === ""
      ? "Select a build folder."
      : tagProblem
        ? tagProblem
        : parsed.problem;

  const pickFolder = async () => {
    setPicking(true);
    const r = await attempt(AppService.PickFolder("Select the build folder"));
    setPicking(false);
    if (r.error) {
      setError(r.error);
      return;
    }
    if (r.value) {
      setContext(r.value);
      if (tag.trim() === "") {
        setTag(suggestTag(r.value));
      }
    }
  };

  const pickDockerfile = async () => {
    setPicking(true);
    const r = await attempt(AppService.PickFile("Select the Dockerfile"));
    setPicking(false);
    if (r.error) {
      setError(r.error);
      return;
    }
    if (r.value) {
      setDockerfile(r.value);
    }
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (problem || busy) {
      return;
    }
    const req: BuildRequest =
      source === "official"
        ? { context: "", dockerfile: "", tag: tagText, build_args: parsed.args, official }
        : { context, dockerfile, tag: tagText, build_args: parsed.args, official: "" };
    setBusy(true);
    setError(null);
    const r = await attempt(TemplateService.Build(req));
    setBusy(false);
    if (r.error || !r.value) {
      setError(r.error ?? { code: "internal", message: "The build did not start.", hint: "" });
      return;
    }
    onStarted(r.value, req);
  };

  return (
    <Modal
      title="Build a template"
      onClose={onClose}
      testId="build-dialog"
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
        <fieldset className="tpl-choice">
          <legend>What to build</legend>
          <label>
            <input type="radio" name={`${ids}-source`} checked={source === "official"} onChange={() => setSource("official")} />{" "}
            An official agent template
          </label>
          <label>
            <input
              type="radio"
              name={`${ids}-source`}
              checked={source === "folder"}
              onChange={() => setSource("folder")}
              data-testid="build-source-folder"
            />{" "}
            A folder with a Dockerfile
          </label>
        </fieldset>

        {source === "official" ? (
          <div className="field">
            <label htmlFor={`${ids}-official`}>Agent</label>
            <select
              id={`${ids}-official`}
              className="input"
              value={official}
              onChange={(e) => setOfficial(e.target.value)}
              data-testid="build-official"
            >
              {OfficialTemplates.map((name) => (
                <option key={name} value={name}>
                  {name}
                </option>
              ))}
            </select>
          </div>
        ) : (
          <>
            <div className="field">
              <span className="tpl-label">Build folder</span>
              <div className="row">
                <button type="button" className="btn" onClick={() => void pickFolder()} disabled={picking} data-testid="build-pick-folder">
                  Select a folder…
                </button>
                <span className="mono tpl-path" data-testid="build-context">
                  <Untrusted value={context} max={Limits.path} empty="No folder" />
                </span>
              </div>
            </div>
            <div className="field">
              <span className="tpl-label">Dockerfile</span>
              <div className="row">
                <button type="button" className="btn" onClick={() => void pickDockerfile()} disabled={picking} data-testid="build-pick-file">
                  Select a file…
                </button>
                {dockerfile ? (
                  <button type="button" className="btn small" onClick={() => setDockerfile("")}>
                    Use the default
                  </button>
                ) : null}
                <span className="mono tpl-path" data-testid="build-dockerfile">
                  <Untrusted value={dockerfile} max={Limits.path} empty="The Dockerfile in the build folder" />
                </span>
              </div>
            </div>
          </>
        )}

        <div className="field">
          <label htmlFor={`${ids}-tag`}>{source === "folder" ? "Template name" : "Template name (optional)"}</label>
          <input
            id={`${ids}-tag`}
            className="input mono"
            value={tag}
            maxLength={MaxRef}
            onChange={(e) => setTag(e.target.value)}
            placeholder="my-template:1"
            autoComplete="off"
            spellCheck={false}
            data-testid="build-tag"
          />
          {source === "official" ? <p className="help">Leave it empty to use the official name.</p> : null}
        </div>

        <div className="field">
          <label htmlFor={`${ids}-args`}>Build arguments</label>
          <textarea
            id={`${ids}-args`}
            className="input mono"
            rows={3}
            value={args}
            onChange={(e) => setArgs(e.target.value)}
            placeholder="KEY=VALUE"
            spellCheck={false}
            data-testid="build-args"
          />
          <p className="help">Write one KEY=VALUE on each line.</p>
        </div>

        {problem && (source === "official" || context !== "" || tag !== "" || args !== "") ? (
          <p className="tpl-problem" role="alert">
            {problem}
          </p>
        ) : null}
        <ErrorNote error={error} title="Cannot build the template" />
      </form>
    </Modal>
  );
}

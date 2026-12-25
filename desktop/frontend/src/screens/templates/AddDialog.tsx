// The dialog that adds a template to this computer. An official agent
// template is not in a registry: Sandpit builds it here, so the dialog lists
// these templates with a Build button. For another template, the user types
// a registry reference. Each button starts a job of the app (lib/jobs.ts).

import { type FormEvent, useId, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { jobPath } from "../../components/JobWatch.tsx";
import { Modal } from "../../components/Modal.tsx";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { FeatureBaseTemplates, useFeature } from "../../lib/features.ts";
import { formatPercent } from "../../lib/format.ts";
import { isDone, jobPercent, phaseWord, putJob, useJobs } from "../../lib/jobs.ts";
import { href } from "../../lib/router.ts";
import { JobService } from "../../lib/services.ts";
import { useAgentTemplates } from "../sandboxes/AgentPicker.tsx";
import { agentReadiness, Agents } from "../sandboxes/model.ts";
import { MaxRef, refProblem } from "./model.ts";

export interface AddDialogProps {
  onClose: () => void;
}

export function AddDialog({ onClose }: AddDialogProps) {
  const ids = useId();
  const baseNames = useFeature(FeatureBaseTemplates);
  const [ref, setRef] = useState("");
  const [problem, setProblem] = useState("");
  const [busy, setBusy] = useState("");
  const [error, setError] = useState<{ title: string; error: AppError } | null>(null);
  const templates = useAgentTemplates();
  const jobs = useJobs();
  const official = Agents.flatMap((a) => {
    const t = templates?.agents?.find((x) => x.agent === a.name);
    return t?.official ? [{ agent: a, name: t.official }] : [];
  });

  const start = async (what: string, title: string, call: () => PromiseLike<unknown>): Promise<boolean> => {
    if (busy) {
      return false;
    }
    setBusy(what);
    setError(null);
    const r = await attempt(call());
    setBusy("");
    if (r.error) {
      setError({ title, error: r.error });
      return false;
    }
    putJob(r.value);
    return true;
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const r = ref.trim();
    const p = refProblem(r);
    setProblem(p);
    if (!p && (await start("pull", "Cannot pull the template", () => JobService.PullTemplate(r)))) {
      onClose();
    }
  };

  return (
    <Modal
      title="Add a template"
      onClose={onClose}
      testId="pull-dialog"
      footer={
        <button type="button" className="btn" onClick={onClose}>
          Close
        </button>
      }
    >
      <div className="tpl-form">
        <section className="tpl-official" aria-labelledby={`${ids}-official`}>
          <h3 id={`${ids}-official`}>Agent templates</h3>
          <p className="help">Sandpit builds the template of an agent on this computer. A new sandbox does this for you, so you need this list only to prepare.</p>
          {templates === null ? <p className="muted">Loading the agent templates…</p> : null}
          <ul data-testid="official-list">
            {official.map(({ agent, name }) => {
              const job = jobs.find((j) => !isDone(j) && j.official === name);
              const r = agentReadiness(templates, agent.name);
              const pct = job ? formatPercent(jobPercent(job)) : "";
              return (
                <li key={name} data-testid={`official-${name}`}>
                  <span className="tpl-official-name">
                    {agent.label} <span className="muted mono">{name}</span>
                  </span>
                  {job ? (
                    <>
                      <span className="badge info">
                        {phaseWord(job)}
                        {pct ? ` ${pct}` : ""}
                      </span>
                      <a className="btn small" href={href(jobPath(job))} aria-label={`Show the job for ${agent.label}`}>
                        Show
                      </a>
                    </>
                  ) : (
                    <>
                      {r ? <span className={`badge ${r.style}`}>{r.style === "ok" ? r.badge : "Not built"}</span> : null}
                      <button
                        type="button"
                        className="btn small"
                        disabled={busy !== ""}
                        onClick={() => void start(name, `Cannot build the template ${name}`, () => JobService.BuildTemplate(name))}
                        aria-label={`${r?.style === "ok" ? "Build again" : "Build"} the template of ${agent.label}`}
                      >
                        {busy === name ? "Starting…" : r?.style === "ok" ? "Build again" : "Build"}
                      </button>
                    </>
                  )}
                </li>
              );
            })}
          </ul>
        </section>
        <form className="tpl-form" onSubmit={(e) => void submit(e)}>
          <div className="field">
            <label htmlFor={`${ids}-ref`}>Template from a registry</label>
            <div className="row">
              <input
                id={`${ids}-ref`}
                className="input mono grow"
                value={ref}
                maxLength={MaxRef}
                onChange={(e) => setRef(e.target.value)}
                placeholder="ghcr.io/itbm-labs/sandpit/base:1"
                autoComplete="off"
                spellCheck={false}
                data-autofocus
                data-testid="pull-ref"
                aria-describedby={`${ids}-help`}
              />
              <button type="submit" className="btn primary" disabled={busy !== "" || ref.trim() === ""}>
                {busy === "pull" ? "Starting…" : "Pull"}
              </button>
            </div>
            <p className="help" id={`${ids}-help`}>
              Type the reference of an image that has the tools of your project, for example the base image of Sandpit.
              {baseNames ? (
                <>
                  {" "}
                  For a base template of Sandpit, type <code>slim</code>, <code>docker</code> or <code>full</code>.
                </>
              ) : null}
            </p>
          </div>
          {problem ? (
            <p className="tpl-problem" role="alert">
              {problem}
            </p>
          ) : null}
        </form>
        {error ? <ErrorNote error={error.error} title={error.title} onDismiss={() => setError(null)} /> : null}
      </div>
    </Modal>
  );
}

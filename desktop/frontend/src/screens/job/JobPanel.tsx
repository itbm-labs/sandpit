// <JobPanel> shows one job of the app: its phases, the progress of the
// phase that runs, Cancel, the output of the build, and the error with
// "Try again". The page of the job and the page of a sandbox that a job
// makes use it.

import { useEffect, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { ProgressBar } from "../../components/ProgressBar.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { EventNames } from "../../lib/events.ts";
import { isDone, type JobItem, jobPercent, type JobPhase, phaseTitle, progressText, retryJob } from "../../lib/jobs.ts";
import { JobService, TemplateService } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { BuildOutput } from "../templates/BuildOutput.tsx";
import { type BuildSource, useBuilds } from "../templates/useBuilds.ts";
import "../templates/templates.css";
import "./job.css";

export interface JobPanelProps {
  job: JobItem;
  /** onRetry gets the new job after "Try again". */
  onRetry: (job: JobItem) => void;
}

type PhaseState = "done" | "running" | "failed" | "waiting";

const phaseStateText: Record<PhaseState, string> = {
  done: "Done",
  running: "Running",
  failed: "Stopped",
  waiting: "Next",
};

/** phaseState returns the state of a phase of a job. */
export function phaseState(job: JobItem, phase: JobPhase): PhaseState {
  if (job.state === "succeeded") {
    return "done";
  }
  const at = job.phases.indexOf(job.phase);
  const i = job.phases.indexOf(phase);
  if (i < at) {
    return "done";
  }
  if (i > at) {
    return "waiting";
  }
  return job.state === "running" ? "running" : "failed";
}

const templateBuilds: BuildSource = {
  event: EventNames.build,
  list: () => TemplateService.Builds(),
  log: (id) => TemplateService.BuildLog(id),
  cancel: (id) => TemplateService.CancelBuild(id),
};

interface JobOutputProps {
  build: string;
  title: string;
  onClose: () => void;
  /** asked is true when the user selected the output, and false when it opened after a failed build. */
  asked: boolean;
}

/** JobOutput shows the output of the build of a job. */
function JobOutput({ build, title, onClose, asked }: JobOutputProps) {
  const b = useBuilds(templateBuilds, () => undefined);
  const { showLog } = b;
  useEffect(() => {
    void showLog(build);
  }, [build, showLog]);
  // The app does not keep the output of old builds. A user who did not ask
  // for the output gets no second error message.
  const drop = b.logError !== null && !asked;
  const closeRef = useRef(onClose);
  useEffect(() => {
    closeRef.current = onClose;
  });
  useEffect(() => {
    if (drop) {
      closeRef.current();
    }
  }, [drop]);
  if (drop) {
    return null;
  }
  return <BuildOutput title={title} info={b.builds.find((x) => x.id === build) ?? null} log={b.log} error={b.logError} onClose={onClose} heading="h2" />;
}

export function JobPanel({ job, onRetry }: JobPanelProps) {
  // null: the user did not select a state yet. The output is then open after
  // a failed build, because it has the reason.
  const [shown, setShown] = useState<boolean | null>(null);
  const output = shown ?? (job.state === "failed" && job.phase === "build");
  const [failure, setFailure] = useState<{ title: string; error: AppError } | null>(null);
  const [asked, setAsked] = useState(false);
  const running = !isDone(job);
  const progress = progressText(job);
  const phase = phaseTitle(job, job.phase);

  const cancel = async () => {
    setFailure(null);
    setAsked(true);
    const r = await attempt(JobService.Cancel(job.id));
    setAsked(false);
    if (r.error) {
      setFailure({ title: "Cannot cancel the job", error: r.error });
    }
  };
  const retry = async () => {
    setFailure(null);
    setAsked(true);
    const r = await attempt(retryJob(job.id));
    setAsked(false);
    if (r.error) {
      setFailure({ title: "Cannot start the job again", error: r.error });
    } else if (r.value) {
      setShown(null);
      onRetry(r.value);
    }
  };

  return (
    <section className="job" aria-label="Progress" data-testid="job-panel" data-state={job.state} data-phase={job.phase}>
      <ol className="job-phases">
        {job.phases.map((p) => {
          const st = phaseState(job, p);
          return (
            <li key={p} className={`job-phase ${st}`} aria-current={st === "running" ? "step" : undefined} data-testid="job-phase" data-phase={p} data-state={st}>
              <span className="job-mark" aria-hidden="true">
                {st === "done" ? "✓" : st === "failed" ? "!" : ""}
              </span>
              <span>{phaseTitle(job, p)}</span>
              <span className="muted">{phaseStateText[st]}</span>
            </li>
          );
        })}
      </ol>
      {running ? (
        <>
          <ProgressBar percent={job.cancelling ? null : jobPercent(job)} label={job.cancelling ? "Cancel the job" : phase} text={progress} />
          <div className="job-line">
            <span data-testid="job-progress">{job.cancelling ? "Sandpit stops the job and removes what it made…" : progress || "This can take some minutes."}</span>
            {job.detail && !job.cancelling ? (
              <span className="muted mono job-detail" data-testid="job-detail">
                <Untrusted value={job.detail} max={200} />
              </span>
            ) : null}
          </div>
          <p className="muted">You can open other screens. The job goes on, and the app tells you when it ends.</p>
        </>
      ) : null}
      {job.state === "failed" ? <ErrorNote error={job.error} title={`Stopped at “${phase}”`} /> : null}
      {failure ? <ErrorNote error={failure.error} title={failure.title} onDismiss={() => setFailure(null)} /> : null}
      <div className="toolbar">
        {running ? (
          <button type="button" className="btn" onClick={() => void cancel()} disabled={job.cancelling || asked} data-testid="job-cancel">
            {job.cancelling ? "Cancelling…" : "Cancel"}
          </button>
        ) : null}
        {job.state === "failed" || job.state === "cancelled" ? (
          <button type="button" className="btn primary" onClick={() => void retry()} disabled={asked} data-testid="job-retry">
            Try again
          </button>
        ) : null}
        {job.build ? (
          <button type="button" className="btn" onClick={() => setShown(!output)} aria-expanded={output} data-testid="job-output">
            {output ? "Hide the build output" : "Show the build output"}
          </button>
        ) : null}
      </div>
      {job.build && output ? <JobOutput build={job.build} title={job.official || job.template.slice(0, Limits.short)} onClose={() => setShown(false)} asked={shown === true} /> : null}
    </section>
  );
}

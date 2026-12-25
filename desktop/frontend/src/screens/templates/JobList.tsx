// <JobList> shows the jobs of the app that make a template: the ones that
// run, with their progress and Cancel, and the ones that failed. The
// Templates screen shows it with the saves that run.

import { useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { jobPath } from "../../components/JobWatch.tsx";
import { ProgressBar } from "../../components/ProgressBar.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { dismissJob, isDone, type JobItem, jobName, jobPercent, phaseTitle, phaseWord, progressText, retryJob } from "../../lib/jobs.ts";
import { href } from "../../lib/router.ts";
import { JobService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";

/** templateJobs returns the jobs that the Templates screen shows. */
export function templateJobs(jobs: readonly JobItem[]): JobItem[] {
  return jobs.filter((j) => j.kind !== "sandbox" && (j.state === "running" || j.state === "failed"));
}

function JobItemRow({ job, onError }: { job: JobItem; onError: (title: string, err: AppError) => void }) {
  const [busy, setBusy] = useState(false);
  const name = cleanText(jobName(job), 200);
  const text = progressText(job);
  const run = async (title: string, call: () => PromiseLike<unknown>) => {
    setBusy(true);
    const r = await attempt(call());
    setBusy(false);
    if (r.error) {
      onError(title, r.error);
    }
  };
  return (
    <li className="tpl-op" data-testid="tpl-job" data-kind={job.kind} data-state={job.state}>
      <span className={`badge ${job.state === "failed" ? "bad" : "info"}`}>{job.state === "failed" ? "Failed" : phaseWord(job)}</span>
      <a className="mono tpl-op-text" href={href(jobPath(job))}>
        <Untrusted value={jobName(job)} max={Limits.path} />
      </a>
      {isDone(job) ? (
        <span className="muted tpl-op-progress">
          <Untrusted value={job.error?.message} max={300} />
        </span>
      ) : (
        <span className="tpl-op-progress">
          <ProgressBar percent={job.cancelling ? null : jobPercent(job)} label={phaseTitle(job, job.phase)} text={text} />
          <span className="muted" data-testid="tpl-job-progress">
            <Untrusted value={text || job.detail} max={200} empty="Waiting…" />
          </span>
        </span>
      )}
      {isDone(job) ? (
        <>
          <button type="button" className="btn small" disabled={busy} onClick={() => void run("Cannot start the job again", () => retryJob(job.id))} aria-label={`Try ${name} again`}>
            Try again
          </button>
          <button type="button" className="btn small" onClick={() => dismissJob(job.id)} aria-label={`Remove ${name} from the list`}>
            Close
          </button>
        </>
      ) : (
        <button
          type="button"
          className="btn small"
          disabled={busy || job.cancelling}
          onClick={() => void run("Cannot cancel the job", () => JobService.Cancel(job.id))}
          aria-label={`Cancel the job for ${name}`}
        >
          {job.cancelling ? "Cancelling…" : "Cancel"}
        </button>
      )}
    </li>
  );
}

export function JobList({ jobs }: { jobs: readonly JobItem[] }) {
  const [failure, setFailure] = useState<{ title: string; error: AppError } | null>(null);
  return (
    <>
      {failure ? <ErrorNote error={failure.error} title={failure.title} onDismiss={() => setFailure(null)} /> : null}
      <ul className="tpl-ops" data-testid="tpl-jobs">
        {jobs.map((j) => (
          <JobItemRow key={j.id} job={j} onError={(title, error) => setFailure({ title, error })} />
        ))}
      </ul>
    </>
  );
}

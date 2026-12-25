// The page of one job of the app (/jobs/:job and /templates/jobs/:job).
// "New sandbox" opens it. When the sandbox is ready, the page goes to the
// terminal of the sandbox. When the user cancels the job, it goes back to
// the list.

import { useEffect, useRef } from "react";
import { jobPath, resultPath } from "../../components/JobWatch.tsx";
import { Page } from "../../components/Page.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { dismissJob, type JobItem, jobName, useJobs, useJobsLoaded } from "../../lib/jobs.ts";
import { currentPath, href, navigate } from "../../lib/router.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { closeToastKey, showToast } from "../../lib/toasts.ts";
import type { ScreenProps } from "../../routes.tsx";
import { JobPanel } from "./JobPanel.tsx";

/** titleOf returns the title of the page of a job. */
export function titleOf(job: JobItem | null): string {
  if (!job) {
    return "Job";
  }
  const name = cleanText(jobName(job), 80);
  switch (job.kind) {
    case "sandbox":
      return `New sandbox ${name}`;
    case "build":
      return `Build the template ${name}`;
    case "pull":
      return "Pull a template";
  }
}

/** openSandbox goes from the page of a finished job to its sandbox. */
function openSandbox(job: JobItem): void {
  if (job.reused || job.note) {
    showToast({
      kind: "info",
      key: `job:${job.id}`,
      title: job.reused ? "You had a sandbox for this agent and this folder already." : `The sandbox ${cleanText(job.name, 80)} is ready.`,
      message: job.reused ? "Sandpit opened it and made no new one. To make a second sandbox, give it a name." : job.note,
    });
  }
  dismissJob(job.id);
  navigate(resultPath(job), { replace: true });
}

export default function JobScreen({ params, path }: ScreenProps) {
  const id = params.job ?? "";
  const jobs = useJobs();
  const loaded = useJobsLoaded();
  const job = jobs.find((j) => j.id === id) ?? null;

  useEffect(() => {
    // The page shows the end of the job itself.
    closeToastKey(`job:${id}`);
  }, [id]);
  // left is the ID of the job whose end the page handled.
  const left = useRef("");
  useEffect(() => {
    // The user can open another page just before the job ends: the address
    // changes before this page goes away. Then the message of <JobWatch>
    // tells the end.
    if (!job || left.current === job.id || currentPath() !== path) {
      return;
    }
    if (job.state === "cancelled") {
      left.current = job.id;
      navigate(job.kind === "sandbox" ? "/sandboxes" : "/templates", { replace: true });
    } else if (job.state === "succeeded" && job.kind === "sandbox") {
      left.current = job.id;
      openSandbox(job);
    }
  }, [job, path]);

  const list = path.startsWith("/templates/") ? "/templates" : "/sandboxes";
  return (
    <Page
      title={titleOf(job)}
      testId="screen-job"
      crumbs={[{ label: list === "/templates" ? "Templates" : "Sandboxes", path: list }]}
      subtitle={
        job?.kind === "sandbox" ? (
          <>
            <Untrusted value={job.agent} max={64} />
            {job.folder ? (
              <>
                {" · "}
                <span className="mono">
                  <Untrusted value={job.folder} max={Limits.path} />
                </span>
              </>
            ) : null}
          </>
        ) : job ? (
          <span className="mono">
            <Untrusted value={job.template} max={Limits.path} />
          </span>
        ) : undefined
      }
    >
      {job ? (
        <>
          <JobPanel job={job} onRetry={(next) => navigate(jobPath(next), { replace: true })} />
          {job.kind !== "sandbox" && job.state === "succeeded" ? (
            <div className="note info" role="status" data-testid="job-done">
              <p>
                The template is ready. Go to <a href={href("/templates")}>Templates</a>, or make a sandbox in <a href={href("/sandboxes")}>Sandboxes</a>.
              </p>
              {job.note ? (
                <p>
                  <Untrusted value={job.note} max={Limits.message} />
                </p>
              ) : null}
            </div>
          ) : null}
        </>
      ) : loaded ? (
        <div className="note info" role="status" data-testid="job-gone">
          <p>
            This job is not there any more. Go back to <a href={href(list)}>{list === "/templates" ? "Templates" : "Sandboxes"}</a>.
          </p>
        </div>
      ) : (
        <p className="muted">Loading the job…</p>
      )}
    </Page>
  );
}

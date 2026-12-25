// <JobWatch> tells the user about the end of each job of the app, on every
// screen. The page of the job and the page of its sandbox show the end
// themselves, so there is no message when the user looks at one of them.

import { useEffect } from "react";
import { type JobItem, jobName, onJobEnd } from "../lib/jobs.ts";
import { currentPath, navigate, pathFor } from "../lib/router.ts";
import { cleanText } from "../lib/text.ts";
import { showToast, type ToastInput } from "../lib/toasts.ts";

/** jobPath returns the route of the page of a job. */
export function jobPath(job: JobItem): string {
  return pathFor(job.kind === "sandbox" ? "/jobs/:job" : "/templates/jobs/:job", { job: job.id });
}

/** resultPath returns the route of what a finished job made. */
export function resultPath(job: JobItem): string {
  if (job.kind !== "sandbox" || !job.sandbox) {
    return job.kind === "sandbox" ? "/sandboxes" : "/templates";
  }
  return job.started ? pathFor("/sandboxes/:id/:tab", { id: job.sandbox, tab: "terminal" }) : pathFor("/sandboxes/:id", { id: job.sandbox });
}

/** jobToast returns the message about the end of a job. */
export function jobToast(job: JobItem): ToastInput {
  const name = cleanText(jobName(job), 80);
  const key = `job:${job.id}`;
  const what = job.kind === "sandbox" ? "sandbox" : "template";
  switch (job.state) {
    case "failed": {
      const verb = job.kind === "sandbox" ? "create" : job.kind === "build" ? "build" : "pull";
      return {
        kind: "error",
        key,
        title: `Cannot ${verb} the ${what} ${name}`,
        message: job.error?.message ?? "The job failed.",
        hint: job.error?.hint,
        action: { label: "Show the job", run: () => navigate(jobPath(job)) },
      };
    }
    case "cancelled":
      return { kind: "info", key, title: job.kind === "sandbox" ? `You cancelled the new sandbox ${name}.` : `You cancelled the job for the template ${name}.`, message: job.note || undefined };
    default:
      if (job.kind !== "sandbox") {
        return { kind: "ok", key, title: `The template ${name} is ready.`, message: job.note || undefined };
      }
      return {
        kind: "ok",
        key,
        title: `The sandbox ${name} is ready.`,
        message: job.reused ? "You had a sandbox for this agent and this folder already. Sandpit made no new one." : job.note || undefined,
        action: { label: job.started ? "Open the terminal" : "Open the sandbox", run: () => navigate(resultPath(job)) },
      };
  }
}

/** showsEnd tells if the page of a path shows the end of a job itself. */
export function showsEnd(job: JobItem, path: string): boolean {
  if (job.state === "cancelled") {
    return false;
  }
  if (path === jobPath(job)) {
    return true;
  }
  if (job.kind !== "sandbox" || !job.sandbox || job.state !== "succeeded") {
    return false;
  }
  const own = pathFor("/sandboxes/:id", { id: job.sandbox });
  return path === own || path.startsWith(`${own}/`);
}

export function JobWatch() {
  useEffect(
    () =>
      onJobEnd((job) => {
        if (!showsEnd(job, currentPath())) {
          showToast(jobToast(job));
        }
      }),
    [],
  );
  return null;
}

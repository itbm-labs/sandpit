// The store of the jobs of the app. A job makes a sandbox, builds an
// official agent template or downloads a template (services.JobService). It
// runs on the Go side, so it goes on when the user opens another screen.
// The store lists the jobs at the start, takes each "sandpit:job" event,
// and keeps the newer state of a job by its number "rev".
//
// The texts of a job come from the daemon, a registry and a builder
// sandbox: treat them as untrusted, and show them only through cleanText or
// <Untrusted>.

import { Events } from "@wailsio/runtime";
import { useSyncExternalStore } from "react";
import { type AppError, Codes, logFailure } from "./errors.ts";
import { EventNames } from "./events.ts";
import { formatBytes, formatPercent } from "./format.ts";
import { JobService } from "./services.ts";
import { cleanText, Limits } from "./text.ts";

/** Kinds of jobs (services.JobKind). */
export type JobKind = "sandbox" | "build" | "pull";

/** JobState is the state of a job (services.JobState). */
export type JobState = "running" | "succeeded" | "failed" | "cancelled";

/** JobPhase is a part of the work of a job (services.JobPhase). */
export type JobPhase = "download" | "build" | "create";

const kinds: readonly string[] = ["sandbox", "build", "pull"];
const states: readonly string[] = ["running", "succeeded", "failed", "cancelled"];
const phaseNames: readonly string[] = ["download", "build", "create"];

/** JobItem is a job as the screens use it. */
export interface JobItem {
  id: string;
  /** rev grows with each change of any job. */
  rev: number;
  kind: JobKind;
  state: JobState;
  phases: JobPhase[];
  phase: JobPhase;
  detail: string;
  doneBytes: number;
  /** totalBytes is 0 when the size is not known. */
  totalBytes: number;
  /** step and steps are the step of the build, or 0. */
  step: number;
  steps: number;
  agent: string;
  folder: string;
  mode: string;
  name: string;
  template: string;
  /** official is the name of the official agent template, or "". */
  official: string;
  /** build is the ID of the build for TemplateService.BuildLog, or "". */
  build: string;
  /** sandbox is the ID of the sandbox when the daemon has it, or "". */
  sandbox: string;
  started: boolean;
  reused: boolean;
  cancelling: boolean;
  note: string;
  error: AppError | null;
  startedAt: string;
}

/** MaxJobs is the largest number of jobs that the store keeps. */
export const MaxJobs = 100;

function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

function str(v: unknown, max: number): string {
  return typeof v === "string" ? v.slice(0, max) : "";
}

function count(v: unknown): number {
  return typeof v === "number" && Number.isFinite(v) && v > 0 ? Math.floor(v) : 0;
}

/** parseJob reads a job of JobService or of an event. It returns null for a value that is not a job. */
export function parseJob(v: unknown): JobItem | null {
  if (!isRecord(v) || typeof v.id !== "string" || v.id === "" || v.id.length > 64) {
    return null;
  }
  if (typeof v.kind !== "string" || !kinds.includes(v.kind) || typeof v.state !== "string" || !states.includes(v.state)) {
    return null;
  }
  const phases = Array.isArray(v.phases) ? (v.phases.filter((p) => phaseNames.includes(p)) as JobPhase[]).slice(0, phaseNames.length) : [];
  const phase = phaseNames.includes(v.phase as string) ? (v.phase as JobPhase) : (phases[0] ?? "create");
  let error: AppError | null = null;
  if (isRecord(v.error)) {
    error = {
      code: cleanText(v.error.code, 64) || Codes.internal,
      message: cleanText(v.error.message, Limits.message) || "The job failed.",
      hint: cleanText(v.error.hint, Limits.message),
    };
  }
  return {
    id: v.id,
    rev: count(v.rev),
    kind: v.kind as JobKind,
    state: v.state as JobState,
    phases: phases.length > 0 ? phases : [phase],
    phase,
    detail: str(v.detail, Limits.message),
    doneBytes: count(v.done_bytes),
    totalBytes: count(v.total_bytes),
    step: count(v.step),
    steps: count(v.steps),
    agent: str(v.agent, Limits.short),
    folder: str(v.folder, 4096),
    mode: str(v.mode, Limits.short),
    name: str(v.name, Limits.short),
    template: str(v.template, Limits.path),
    official: str(v.official, Limits.short),
    build: str(v.build, Limits.short),
    sandbox: str(v.sandbox, Limits.short),
    started: v.started === true,
    reused: v.reused === true,
    cancelling: v.cancelling === true,
    note: str(v.note, Limits.message),
    error,
    startedAt: str(v.started_at, 64),
  };
}

let jobs = new Map<string, JobItem>();
let list: readonly JobItem[] = [];
let loaded = false;
const subs = new Set<() => void>();
const endListeners = new Set<(job: JobItem) => void>();
let off: (() => void) | null = null;

function changed(): void {
  list = [...jobs.values()];
  for (const cb of Array.from(subs)) {
    cb();
  }
}

/** isDone tells if a job ended. */
export function isDone(job: JobItem): boolean {
  return job.state !== "running";
}

/**
 * putJob adds a job of JobService or of an event to the store, unless the
 * store has a newer state of it. It returns the job that the store has, or
 * null for a value that is not a job.
 */
export function putJob(v: unknown): JobItem | null {
  const job = parseJob(v);
  if (!job) {
    return null;
  }
  const old = jobs.get(job.id);
  if (old && old.rev >= job.rev) {
    return old;
  }
  jobs.set(job.id, job);
  while (jobs.size > MaxJobs) {
    const first = [...jobs.values()].find((j) => isDone(j)) ?? list[0];
    if (!first || !jobs.delete(first.id)) {
      break;
    }
  }
  changed();
  return job;
}

function onEvent(data: unknown): void {
  const id = isRecord(data) && typeof data.id === "string" ? data.id : "";
  const before = jobs.get(id);
  const job = putJob(data);
  if (job && job !== before && isDone(job) && !(before && isDone(before))) {
    for (const cb of Array.from(endListeners)) {
      cb(job);
    }
  }
}

/** startJobs starts the store. A second call does nothing. */
export function startJobs(): void {
  if (off) {
    return;
  }
  off = Events.On(EventNames.job, (ev) => onEvent(ev.data));
  JobService.List().then(
    (all) => {
      for (const j of all ?? []) {
        putJob(j);
      }
      loaded = true;
      changed();
    },
    (err: unknown) => {
      logFailure("the list of the jobs failed", err);
      loaded = true;
      changed();
    },
  );
}

/** stopJobs stops the store and drops the jobs. Tests use it. */
export function stopJobs(): void {
  off?.();
  off = null;
  jobs = new Map();
  list = [];
  loaded = false;
  endListeners.clear();
}

/** onJobEnd calls cb when a job ends while the page shows. */
export function onJobEnd(cb: (job: JobItem) => void): () => void {
  endListeners.add(cb);
  return () => {
    endListeners.delete(cb);
  };
}

/** dismissJob drops a finished job. */
export function dismissJob(id: string): void {
  JobService.Dismiss(id).catch((err: unknown) => logFailure("the job did not go away", err));
  if (jobs.delete(id)) {
    changed();
  }
}

/** retryJob starts a job again that failed or was cancelled, and returns the new job. */
export async function retryJob(id: string): Promise<JobItem | null> {
  const next = putJob(await JobService.Retry(id));
  if (jobs.delete(id)) {
    changed();
  }
  return next;
}

function subscribe(cb: () => void): () => void {
  subs.add(cb);
  return () => {
    subs.delete(cb);
  };
}

/** useJobs returns the jobs in the order of their start. */
export function useJobs(): readonly JobItem[] {
  return useSyncExternalStore(
    subscribe,
    () => list,
    () => list,
  );
}

/** useJobsLoaded tells if the store has the list of the Go side. */
export function useJobsLoaded(): boolean {
  return useSyncExternalStore(
    subscribe,
    () => loaded,
    () => loaded,
  );
}

/** sandboxJob returns the job that makes a sandbox now, or null. */
export function sandboxJob(all: readonly JobItem[], sandbox: string): JobItem | null {
  return all.find((j) => j.kind === "sandbox" && !isDone(j) && j.sandbox !== "" && j.sandbox === sandbox) ?? null;
}

/** phaseTitle returns the name of a phase of a job, for example "Download the base image". */
export function phaseTitle(job: JobItem, phase: JobPhase): string {
  switch (phase) {
    case "download":
      return job.official ? "Download the base image" : "Download the template";
    case "build":
      return "Build the agent template";
    case "create":
      return "Create the sandbox";
  }
}

/** phaseWord returns one word for the phase that runs now, for the state badge. */
export function phaseWord(job: JobItem): string {
  if (job.cancelling) {
    return "Cancelling";
  }
  return job.phase === "download" ? "Downloading" : job.phase === "build" ? "Building" : "Creating";
}

/** jobPercent returns how far the phase of a job is, from 0 to 100, or null when it is not known. */
export function jobPercent(job: JobItem): number | null {
  if (job.phase === "download" && job.totalBytes > 0) {
    return Math.min(100, (job.doneBytes / job.totalBytes) * 100);
  }
  if (job.phase === "build" && job.steps > 0 && job.step > 0) {
    return Math.min(100, ((job.step - 1) / job.steps) * 100);
  }
  return null;
}

/**
 * progressText tells how far the phase of a job is, for example "734 MiB of
 * 1.43 GiB (50 %)" or "Step 3 of 7". It is "" when it is not known.
 */
export function progressText(job: JobItem): string {
  if (job.phase === "download" && job.totalBytes > 0) {
    const done = Math.min(job.doneBytes, job.totalBytes);
    return `${formatBytes(done)} of ${formatBytes(job.totalBytes)} (${formatPercent(jobPercent(job))})`;
  }
  if (job.phase === "download" && job.doneBytes > 0) {
    return formatBytes(job.doneBytes);
  }
  if (job.phase === "build" && job.steps > 0 && job.step > 0) {
    return `Step ${Math.min(job.step, job.steps)} of ${job.steps}`;
  }
  return "";
}

/** defaultName returns the name that the daemon gives a sandbox: <agent>-<folder name>. */
export function defaultName(agent: string, workspace: string): string {
  const base = workspace.split(/[\\/]/).filter(Boolean).pop() ?? "";
  return base ? `${agent}-${base}` : agent;
}

/** jobName returns the name of what a job makes. The text is not clean. */
export function jobName(job: JobItem): string {
  if (job.kind === "sandbox") {
    return job.name || defaultName(job.agent, job.folder);
  }
  return job.official || job.template;
}

// The job store: the parse of the untrusted data, the order of the states
// by "rev", the end of a job, and the progress texts.

import { act, renderHook, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { mockCalls, mockState } from "../mock/index.ts";
import { probes } from "../mock/probes.ts";
import { emit } from "../mock/runtime.ts";
import { continues, continueTaken } from "./continue.ts";
import { EventNames } from "./events.ts";
import {
  dismissJob,
  type JobItem,
  jobPercent,
  MaxJobs,
  onJobEnd,
  parseJob,
  phaseTitle,
  phaseWord,
  progressText,
  putJob,
  retryJob,
  sandboxJob,
  startJobs,
  useJobs,
  useJobsLoaded,
} from "./jobs.ts";
import { JobService } from "./services.ts";

function data(over: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: "job-1",
    kind: "sandbox",
    rev: 1,
    state: "running",
    phases: ["download", "build", "create"],
    phase: "download",
    done_bytes: 0,
    total_bytes: 0,
    agent: "claude",
    folder: "/src/app",
    official: "claude-code",
    started: true,
    reused: false,
    cancelling: false,
    started_at: "2026-01-02T03:04:05Z",
    ...over,
  };
}

function job(over: Record<string, unknown> = {}): JobItem {
  const j = parseJob(data(over));
  if (!j) {
    throw new Error("not a job");
  }
  return j;
}

describe("parseJob", () => {
  it("reads a job", () => {
    const j = job({ done_bytes: 5, total_bytes: 10, error: { code: "internal", message: `no${probes.bidi}`, hint: "Try again." } });
    expect(j).toMatchObject({ id: "job-1", kind: "sandbox", state: "running", phase: "download", doneBytes: 5, totalBytes: 10, agent: "claude", started: true });
    expect(j.error?.hint).toBe("Try again.");
    expect(j.error?.message).not.toMatch(/[\u202A-\u202E\u2066-\u2069]/);
  });

  it.each([null, undefined, 1, "job", [], {}, data({ id: "" }), data({ id: 7 }), data({ id: "x".repeat(65) }), data({ kind: "rm" }), data({ state: "done" }), data({ state: null })])(
    "refuses %j",
    (v) => {
      expect(parseJob(v)).toBeNull();
    },
  );

  it("replaces values that are not valid", () => {
    const j = job({ rev: "9", phases: ["x", "build", 7], phase: "x", done_bytes: -1, total_bytes: Number.NaN, agent: 5, error: "boom", started: "yes" });
    expect(j).toMatchObject({ rev: 0, phases: ["build"], phase: "build", doneBytes: 0, totalBytes: 0, agent: "", error: null, started: false });
    expect(job({ phases: null, phase: null }).phases).toEqual(["create"]);
    expect(job({ detail: "x".repeat(100_000) }).detail.length).toBeLessThanOrEqual(2000);
  });

  it("takes any value with no exception, and gives numbers and texts in their limits", () => {
    // A small generator with a fixed seed, so that a failure repeats.
    let seed = 42;
    const next = (n: number) => {
      seed = (seed * 1103515245 + 12345) & 0x7fffffff;
      return seed % n;
    };
    const values: unknown[] = [null, undefined, true, -1, 0, 1.5, 1e300, Number.NaN, Infinity, "", "download", "running", "sandbox", probes.control, "y".repeat(9000), [], ["build"], [null, {}], {}, { message: 3 }];
    const keys = Object.keys(data({ detail: "", error: null, name: "", template: "", build: "", sandbox: "", note: "", mode: "" }));
    for (let i = 0; i < 3000; i++) {
      const d = data();
      for (let k = 0; k < 6; k++) {
        d[keys[next(keys.length)]] = values[next(values.length)];
      }
      const j = parseJob(d);
      if (!j) {
        continue;
      }
      expect(j.phases.length).toBeGreaterThan(0);
      for (const n of [j.rev, j.doneBytes, j.totalBytes]) {
        expect(Number.isFinite(n) && n >= 0).toBe(true);
      }
      const p = jobPercent(j);
      expect(p === null || (p >= 0 && p <= 100)).toBe(true);
      expect(progressText(j).length).toBeLessThan(200);
      expect(j.detail.length + j.note.length).toBeLessThanOrEqual(4000);
    }
  });
});

describe("the job store", () => {
  it("lists the jobs at the start, and keeps the newer state of a job", async () => {
    mockState().jobs = [data({ rev: 4, phase: "build" }) as never];
    startJobs();
    act(() => emit(EventNames.job, data({ rev: 7, phase: "create" })));
    const { result } = renderHook(() => ({ jobs: useJobs(), loaded: useJobsLoaded() }));
    await waitFor(() => expect(result.current.loaded).toBe(true));
    // The list has an older state than the event.
    expect(result.current.jobs.map((j) => [j.id, j.rev, j.phase])).toEqual([["job-1", 7, "create"]]);
    act(() => emit(EventNames.job, data({ rev: 6, phase: "build" })));
    expect(result.current.jobs[0].phase).toBe("create");
    act(() => emit(EventNames.job, probes.img));
    expect(result.current.jobs).toHaveLength(1);
  });

  it("tells the end of a job one time", () => {
    startJobs();
    const ends: string[] = [];
    onJobEnd((j) => ends.push(`${j.id} ${j.state}`));
    emit(EventNames.job, data({ rev: 1 }));
    emit(EventNames.job, data({ rev: 2, state: "failed" }));
    emit(EventNames.job, data({ rev: 2, state: "failed" }));
    emit(EventNames.job, data({ rev: 3, state: "failed" }));
    // The page can load after all other events of a job.
    emit(EventNames.job, data({ id: "job-2", rev: 4, state: "succeeded" }));
    expect(ends).toEqual(["job-1 failed", "job-2 succeeded"]);
  });

  it("marks the sandbox of a continued conversation at the end of its job", () => {
    startJobs();
    const seen: boolean[] = [];
    onJobEnd((j) => seen.push(continues(j.sandbox)));
    emit(EventNames.job, data({ rev: 1, continue: true, sandbox: "sb-1" }));
    expect(continues("sb-1")).toBe(false);
    // The mark is there before a screen knows the end of the job.
    emit(EventNames.job, data({ rev: 2, continue: true, sandbox: "sb-1", state: "succeeded" }));
    emit(EventNames.job, data({ id: "job-2", rev: 3, sandbox: "sb-2", state: "succeeded" }));
    expect(seen).toEqual([true, false]);
    continueTaken("sb-1");
  });

  it("drops the oldest finished jobs over the limit, and no job that runs", () => {
    const { result } = renderHook(() => useJobs());
    act(() => {
      putJob(data({ id: "run", rev: 1 }));
      for (let i = 0; i < MaxJobs + 5; i++) {
        putJob(data({ id: `j${i}`, rev: i + 2, state: "succeeded" }));
      }
    });
    expect(result.current).toHaveLength(MaxJobs);
    expect(result.current[0].id).toBe("run");
    expect(result.current[1].id).toBe("j6");
  });

  it("starts a failed job again and drops the old one", async () => {
    mockState().jobError = { phase: "create", code: "internal", message: "boom", hint: "" };
    startJobs();
    const { result } = renderHook(() => useJobs());
    await act(async () => {
      putJob(await JobService.CreateSandbox({ agent: "claude", workspace: "/src/x", mode: "direct" as never }, "" as never));
    });
    await waitFor(() => expect(result.current[0]?.state).toBe("failed"));
    const old = result.current[0].id;
    await act(async () => {
      expect((await retryJob(old))?.state).toBe("running");
    });
    await waitFor(() => expect(result.current.map((j) => j.state)).toEqual(["succeeded"]));
    act(() => dismissJob(result.current[0].id));
    expect(result.current).toEqual([]);
    await waitFor(() => expect(mockCalls("JobService.Dismiss")).toHaveLength(1));
  });

  it("finds the job of a sandbox", () => {
    const jobs = [job({ id: "a" }), job({ id: "b", sandbox: "sb-1" }), job({ id: "c", sandbox: "sb-2", state: "failed" })];
    expect(sandboxJob(jobs, "sb-1")?.id).toBe("b");
    expect(sandboxJob(jobs, "sb-2")).toBeNull();
    expect(sandboxJob(jobs, "")).toBeNull();
  });
});

describe("the texts of a job", () => {
  it("shows the bytes of a download", () => {
    const j = job({ done_bytes: 770 * 1024 * 1024, total_bytes: 1540 * 1024 * 1024 });
    expect(jobPercent(j)).toBe(50);
    expect(progressText(j)).toBe("770 MiB of 1.50 GiB (50 %)");
    expect(jobPercent(job({ done_bytes: 9 }))).toBeNull();
    expect(progressText(job({ done_bytes: 2048 }))).toBe("2.00 KiB");
    expect(progressText(job({ done_bytes: 20, total_bytes: 10 }))).toBe("10 B of 10 B (100 %)");
  });

  it("knows no part of a build that is done", () => {
    const j = job({ phase: "build", done_bytes: 5, total_bytes: 10 });
    expect(jobPercent(j)).toBeNull();
    expect(progressText(j)).toBe("");
  });

  it("names the phases", () => {
    expect(phaseTitle(job(), "download")).toBe("Download the base image");
    expect(phaseTitle(job({ official: "" }), "download")).toBe("Download the template");
    expect(phaseWord(job({ phase: "build" }))).toBe("Building");
    expect(phaseWord(job({ cancelling: true }))).toBe("Cancelling");
  });
});

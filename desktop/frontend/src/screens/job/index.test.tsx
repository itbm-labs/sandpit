// The page of a job: the phases, the progress, Cancel, the output of the
// build, the error with "Try again", and what the page opens at the end.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { App } from "../../App.tsx";
import { startDaemonWatch } from "../../lib/daemon.ts";
import { startEvents } from "../../lib/events.ts";
import { putJob, startJobs } from "../../lib/jobs.ts";
import { navigate } from "../../lib/router.ts";
import { type api, JobService } from "../../lib/services.ts";
import { mockCalls, mockState } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import { emit } from "../../mock/runtime.ts";

const direct = "direct" as api.WorkspaceMode;

/** open starts a job and shows its page. */
async function open(call: () => PromiseLike<{ id: string } | null>): Promise<string> {
  startEvents();
  startDaemonWatch();
  startJobs();
  const job = await call();
  if (!job) {
    throw new Error("no job");
  }
  putJob(job);
  act(() => navigate(`${(job as { kind?: string }).kind === "sandbox" ? "" : "/templates"}/jobs/${job.id}`));
  render(<App />);
  await screen.findByTestId("screen-job");
  return job.id;
}

const phases = () => screen.getAllByTestId("job-phase").map((p) => `${p.dataset.phase} ${p.dataset.state}`);

describe("Job page", () => {
  it("downloads, builds and creates, and then opens the terminal", async () => {
    const st = mockState();
    st.templates = [];
    st.jobHold = "download";
    await open(() => JobService.CreateSandbox({ agent: "claude", workspace: "/home/dev/src/api", mode: direct }, "" as never));
    await waitFor(() => expect(screen.getByTestId("job-progress").textContent).toBe("731 MiB of 1.43 GiB (50 %)"));
    expect(phases()).toEqual(["download running", "build waiting", "create waiting"]);
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("New sandbox claude-api");
    expect(screen.getByTestId("nav-sandboxes").getAttribute("aria-current")).toBe("true");
    expect(screen.queryByTestId("job-output")).toBeNull();
    st.jobHold = "build";
    await waitFor(() => expect(screen.getByTestId("job-progress").textContent).toBe("Step 2 of 4"));
    expect(phases()).toEqual(["download done", "build running", "create waiting"]);
    fireEvent.click(screen.getByTestId("job-output"));
    await waitFor(() => expect(screen.getByTestId("build-log-text").textContent).toContain("#6 [2/4] RUN curl"));
    st.jobHold = "";
    await waitFor(() => expect(window.location.hash).toMatch(/^#\/sandboxes\/sb-[0-9]+\/terminal$/));
    expect(await screen.findByTestId("terminal-tab", undefined, { timeout: 10_000 })).toBeTruthy();
    // The page shows the end itself, and the job goes away.
    expect(screen.queryByTestId("toast")).toBeNull();
    expect(mockState().jobs).toEqual([]);
  });

  it("cancels the job and goes back to the list", async () => {
    mockState().jobHold = "create";
    await open(() => JobService.CreateSandbox({ agent: "claude", workspace: "/home/dev/src/api", mode: direct }, "" as never));
    fireEvent.click(screen.getByTestId("job-cancel"));
    await waitFor(() => expect(window.location.hash).toBe("#/sandboxes"));
    const toast = await screen.findByTestId("toast");
    expect(toast.textContent).toContain("You cancelled the new sandbox claude-api.");
    expect(mockState().sandboxes).toHaveLength(4);
  });

  it("does not take the user back when the job ends just after a change of the page", async () => {
    mockState().jobHold = "create";
    const id = await open(() => JobService.CreateSandbox({ agent: "claude", workspace: "/home/dev/src/api", mode: direct }, "" as never));
    const job = mockState().jobs.find((j) => j.id === id)!;
    act(() => {
      // The page still shows, because the browser sends the event of the
      // new address later.
      window.location.hash = "#/policy";
      emit("sandpit:job", { ...job, rev: job.rev + 1000, state: "succeeded", sandbox: "sb-7f3a9c", name: "claude-api" });
    });
    expect(await screen.findByTestId("screen-policy")).toBeTruthy();
    expect(window.location.hash).toBe("#/policy");
    expect(screen.getByTestId("toast").textContent).toContain("The sandbox claude-api is ready.");
  });

  it("shows the error of the phase and tries again", async () => {
    const st = mockState();
    st.jobError = { phase: "build", code: "internal", message: "the build failed: no network", hint: "Check the network." };
    await open(() => JobService.CreateSandbox({ agent: "gemini", workspace: "/home/dev/src/api", mode: direct }, "" as never));
    const note = await screen.findByTestId("error-note");
    expect(note.textContent).toContain("Stopped at “Build the agent template”: the build failed: no network");
    expect(note.textContent).toContain("Check the network.");
    expect(phases()).toEqual(["build failed", "create waiting"]);
    fireEvent.click(screen.getByTestId("job-retry"));
    await waitFor(() => expect(window.location.hash).toMatch(/^#\/sandboxes\/sb-/));
    expect(mockCalls("JobService.Retry")).toHaveLength(1);
  });

  it("shows the build output after a failed build, and only then", async () => {
    const st = mockState();
    st.jobError = { phase: "build", code: "internal", message: "the build failed", hint: "" };
    await open(() => JobService.CreateSandbox({ agent: "gemini", workspace: "/home/dev/src/api", mode: direct }, "" as never));
    await screen.findByTestId("error-note");
    expect(await screen.findByTestId("build-log-text")).toBeTruthy();
    const button = screen.getByTestId("job-output");
    expect(button.getAttribute("aria-expanded")).toBe("true");
    fireEvent.click(button);
    expect(screen.queryByTestId("build-log")).toBeNull();
    expect(button.getAttribute("aria-expanded")).toBe("false");
  });

  it("keeps the build output closed when the create fails", async () => {
    const st = mockState();
    st.jobError = { phase: "create", code: "internal", message: "no space", hint: "" };
    await open(() => JobService.CreateSandbox({ agent: "gemini", workspace: "/home/dev/src/api", mode: direct }, "" as never));
    await screen.findByTestId("error-note");
    expect(screen.getByTestId("job-output").getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByTestId("build-log")).toBeNull();
  });

  it("opens the sandbox that the daemon had already, and says so", async () => {
    const old = mockState().sandboxes[0];
    await open(() => JobService.CreateSandbox({ agent: old.agent, workspace: old.workspace, mode: old.mode as api.WorkspaceMode }, "" as never));
    await waitFor(() => expect(window.location.hash).toBe(`#/sandboxes/${old.id}/terminal`));
    expect((await screen.findByTestId("toast")).textContent).toContain("You had a sandbox for this agent and this folder already.");
    expect(mockState().sandboxes).toHaveLength(4);
  });

  it("shows the end of a template build", async () => {
    await open(() => JobService.BuildTemplate("gemini"));
    expect(screen.getByTestId("nav-templates").getAttribute("aria-current")).toBe("true");
    expect((await screen.findByTestId("job-done")).textContent).toContain("The template is ready.");
    expect(phases()).toEqual(["build done"]);
  });

  it("tells when the job is not there any more", async () => {
    startJobs();
    startDaemonWatch();
    act(() => navigate("/jobs/job-77"));
    render(<App />);
    expect((await screen.findByTestId("job-gone")).textContent).toContain("This job is not there any more.");
  });

  it("shows texts of the daemon as text", async () => {
    startJobs();
    startDaemonWatch();
    act(() => navigate("/jobs/job-9"));
    const { container } = render(<App />);
    const j = { id: "job-9", kind: "sandbox", state: "running", phases: ["build", "create"], phase: "build", step: 1, steps: 2, agent: probes.img, folder: probes.bidi, name: probes.svg, detail: probes.iframe, build: "b" };
    act(() => emit("sandpit:job", { ...j, rev: 1 }));
    expect((await screen.findByTestId("job-detail")).textContent).toContain(probes.iframe.slice(0, 20));
    act(() => emit("sandpit:job", { ...j, rev: 2, state: "failed", error: { code: "x", message: probes.script, hint: probes.control } }));
    expect(within(await screen.findByTestId("job-panel")).getByTestId("error-note").textContent).toContain(probes.script.slice(0, 10));
    // The app has no output of this build: it does not open by itself, and
    // gives no second error.
    await waitFor(() => expect(screen.getByTestId("job-output").getAttribute("aria-expanded")).toBe("false"));
    expect(screen.getAllByTestId("error-note")).toHaveLength(1);
    expect(container.querySelector("img, iframe, script, svg")).toBeNull();
    expect(container.textContent).not.toMatch(/[\u202A-\u202E\u2066-\u2069]/);
  });
});

// The Templates screen against the mock services: each action calls the
// right binding with the right arguments, the progress of a pull and the
// output of a build show, and template data shows only as text.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { JobWatch } from "../../components/JobWatch.tsx";
import { Toasts } from "../../components/Toasts.tsx";
import { startEvents } from "../../lib/events.ts";
import { startJobs } from "../../lib/jobs.ts";
import { JobService } from "../../lib/services.ts";
import { mockCalls, mockState, resetMock } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import { emit } from "../../mock/runtime.ts";
import TemplatesScreen from "./index.tsx";

function renderScreen() {
  return render(<TemplatesScreen />);
}

async function loaded(): Promise<void> {
  await waitFor(() => expect(screen.getAllByTestId("template-row").length).toBe(3));
}

function templateRow(ref: string): HTMLElement {
  const el = screen.getAllByTestId("template-row").find((r) => r.dataset.ref === ref);
  if (!el) {
    throw new Error(`no row ${ref}`);
  }
  return el;
}

function addSaved(): void {
  mockState().templates.push({
    id: "tpl-saved",
    ref: "fix-login:1",
    digest: "sha256:aa11bb22cc33dd44",
    agent: "claude",
    in_use: false,
    pulled_at: new Date().toISOString(),
    size_bytes: 900 << 20,
    labels: { "org.opencontainers.image.base.name": "sandpit.invalid/claude-code:3f1c9a7be204" },
  });
}

const claude = "sandpit.invalid/claude-code:3f1c9a7be204";
const shell = "ghcr.io/itbm-labs/sandpit/base:1";

describe("Templates screen", () => {
  it("lists the templates and the saved templates", async () => {
    addSaved();
    renderScreen();
    await loaded();
    expect(within(templateRow(claude)).getByText("In use")).toBeTruthy();
    expect(within(templateRow(claude)).getByText("5f1c0d9e7a2b")).toBeTruthy();
    const saved = screen.getAllByTestId("saved-row");
    expect(saved.map((r) => r.dataset.ref)).toEqual(["fix-login:1"]);
    expect(within(saved[0]).getByTestId("saved-base").textContent).toBe("claude-code:3f1c9a7be204Built on this computer");
    // The full reference is in the tooltip.
    expect(within(templateRow(claude)).getByTestId("ref-name").title).toBe(claude);
    expect(within(templateRow(shell)).getByTestId("ref-name").textContent).toBe("base:1ghcr.io/itbm-labs/sandpit");
    expect(screen.getByText("3 templates, 1 saved template")).toBeTruthy();
    expect(screen.getByTestId("builds-empty")).toBeTruthy();
    expect(mockCalls("TemplateService.List").length).toBe(1);
    expect(mockCalls("TemplateService.Builds").length).toBe(1);
  });

  it("shows the shared disk space, also before a removal", async () => {
    addSaved();
    renderScreen();
    await loaded();
    expect(within(templateRow(shell)).getByTestId("template-size").textContent).toBe("922 MiB500 MiB shared");
    expect(within(screen.getByTestId("saved-row")).getByTestId("template-size").textContent).toBe("900 MiB");
    fireEvent.click(within(templateRow(shell)).getByRole("button", { name: `Remove ${shell}` }));
    expect(screen.getByTestId("remove-space").textContent).toBe("This frees 422 MiB. Other templates use the other 500 MiB.");
  });

  it("shows an empty saved list", async () => {
    renderScreen();
    await loaded();
    expect(screen.getByTestId("saved-empty").textContent).toContain("Save a sandbox");
  });

  it("removes a template after a confirmation, and not one in use", async () => {
    renderScreen();
    await loaded();
    const inUse = within(templateRow(claude)).getByRole("button", { name: `Remove ${claude}` }) as HTMLButtonElement;
    expect(inUse.disabled).toBe(true);
    fireEvent.click(within(templateRow(shell)).getByRole("button", { name: `Remove ${shell}` }));
    expect(mockCalls("TemplateService.Remove").length).toBe(0);
    fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Remove" }));
    await waitFor(() => expect(screen.getAllByTestId("template-row").length).toBe(2));
    expect(mockCalls("TemplateService.Remove").map((c) => c.args)).toEqual([["tpl-3"]]);
    expect(screen.getByTestId("templates-note").textContent).toContain(`Removed the template ${shell}`);
  });

  it("pulls a template and shows its progress", async () => {
    resetMock("demo", { opDelay: 0 });
    mockState().jobHold = "download";
    startEvents();
    startJobs();
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Add a template" }));
    const dialog = screen.getByTestId("pull-dialog");
    expect((within(dialog).getByTestId("pull-ref") as HTMLInputElement).placeholder).toBe("ghcr.io/itbm-labs/sandpit/base:1");
    const pull = within(dialog).getByRole("button", { name: "Pull" }) as HTMLButtonElement;
    expect(pull.disabled).toBe(true);
    fireEvent.change(within(dialog).getByTestId("pull-ref"), { target: { value: "  ghcr.io/acme/tools:2 " } });
    fireEvent.click(pull);
    await waitFor(() => expect(screen.queryByTestId("pull-dialog")).toBeNull());
    expect(mockCalls("JobService.PullTemplate").map((c) => c.args)).toEqual([["ghcr.io/acme/tools:2"]]);
    const row = screen.getByTestId("tpl-job");
    expect(row.dataset.kind).toBe("pull");
    await waitFor(() => expect(within(row).getByTestId("tpl-job-progress").textContent).toBe("731 MiB of 1.43 GiB (50 %)"));
    expect(within(row).getByRole("progressbar").getAttribute("aria-valuenow")).toBe("50");
    mockState().jobHold = "";
    await waitFor(() => expect(screen.getAllByTestId("template-row").length).toBe(4), { timeout: 3000 });
    expect(screen.queryByTestId("tpl-job")).toBeNull();
  });

  it("cancels a pull", async () => {
    mockState().jobHold = "download";
    startJobs();
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Add a template" }));
    fireEvent.change(screen.getByTestId("pull-ref"), { target: { value: "ghcr.io/acme/tools:2" } });
    fireEvent.click(screen.getByRole("button", { name: "Pull" }));
    const row = await screen.findByTestId("tpl-job");
    fireEvent.click(within(row).getByRole("button", { name: "Cancel the job for ghcr.io/acme/tools:2" }));
    await waitFor(() => expect(screen.queryByTestId("tpl-job")).toBeNull());
    expect(mockCalls("JobService.Cancel")).toHaveLength(1);
    expect(screen.getAllByTestId("template-row").length).toBe(3);
  });

  it("lists the official agent templates and builds one", async () => {
    mockState().jobHold = "build";
    startJobs();
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Add a template" }));
    const ready = await screen.findByTestId("official-codex");
    expect(ready.textContent).toContain("Ready");
    expect(within(ready).getByRole("button", { name: "Build again the template of Codex CLI" })).toBeTruthy();
    const kiro = screen.getByTestId("official-kiro");
    expect(kiro.textContent).toContain("Not built");
    fireEvent.click(within(kiro).getByRole("button", { name: "Build the template of Kiro CLI" }));
    await waitFor(() => expect(kiro.textContent).toContain("Building"));
    expect(mockCalls("JobService.BuildTemplate").map((c) => c.args)).toEqual([["kiro"]]);
    expect(within(kiro).getByRole("link", { name: "Show the job for Kiro CLI" }).getAttribute("href")).toMatch(/^#\/templates\/jobs\/job-/);
    mockState().jobHold = "";
    // The dialog and the list follow the end of the job.
    await waitFor(() => expect(kiro.textContent).toContain("Ready"));
    expect(screen.getAllByTestId("template-row").length).toBe(4);
  });

  it("keeps a failed build in the list, and builds it again", async () => {
    mockState().jobError = { phase: "build", code: "internal", message: "step 3 failed", hint: "" };
    startJobs();
    renderScreen();
    await loaded();
    await JobService.BuildTemplate("gemini");
    const row = await screen.findByTestId("tpl-job");
    await waitFor(() => expect(row.dataset.state).toBe("failed"));
    expect(row.textContent).toContain("step 3 failed");
    fireEvent.click(within(row).getByRole("button", { name: "Try gemini again" }));
    await waitFor(() => expect(screen.getAllByTestId("template-row").length).toBe(4));
    expect(screen.queryByTestId("tpl-job")).toBeNull();
  });

  it("shows the first template action when there are no templates", async () => {
    resetMock("empty", { opDelay: 0 });
    renderScreen();
    await waitFor(() => expect(screen.getByTestId("templates-empty").textContent).toContain("There are no templates."));
    fireEvent.click(screen.getByRole("button", { name: "Add a template now" }));
    expect(screen.getByTestId("pull-dialog")).toBeTruthy();
  });

  it("names the base templates only when the daemon knows them", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Add a template" }));
    await waitFor(() => expect(screen.getByTestId("pull-dialog").textContent).toContain("type slim, docker or full"));
    fireEvent.change(screen.getByTestId("pull-ref"), { target: { value: "docker" } });
    fireEvent.click(within(screen.getByTestId("pull-dialog")).getByRole("button", { name: "Pull" }));
    await waitFor(() => expect(screen.queryByTestId("pull-dialog")).toBeNull());
    expect(mockCalls("JobService.PullTemplate").map((c) => c.args)).toEqual([["docker"]]);

    delete mockState().info.features;
    const asked = mockCalls("SystemService.Info").length;
    fireEvent.click(screen.getByRole("button", { name: "Add a template" }));
    await waitFor(() => expect(mockCalls("SystemService.Info").length).toBeGreaterThan(asked));
    await act(async () => undefined);
    expect(screen.getByTestId("pull-dialog").textContent).toContain("Type the reference of an image");
    expect(screen.getByTestId("pull-dialog").textContent).not.toContain("slim");
  });

  it("shows the warnings of a pull", async () => {
    mockState().jobHold = "download";
    startEvents();
    startJobs();
    renderScreen();
    const { container } = render(
      <>
        <JobWatch />
        <Toasts />
      </>,
    );
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Add a template" }));
    fireEvent.change(screen.getByTestId("pull-ref"), { target: { value: "docker" } });
    fireEvent.click(within(screen.getByTestId("pull-dialog")).getByRole("button", { name: "Pull" }));
    await screen.findByTestId("tpl-job");
    // The Go side makes one note of the warnings of the daemon.
    mockState().jobs.at(-1)!.note = "The registry has no image for docker <img src=x>.";
    mockState().jobHold = "";
    const toast = await screen.findByTestId("toast", {}, { timeout: 3000 });
    expect(toast.textContent).toContain("The template docker is ready.");
    expect(toast.textContent).toContain("The registry has no image for docker <img");
    expect(container.querySelector("img")).toBeNull();
  });

  it("refuses a bad template name before the call", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Add a template" }));
    const dialog = screen.getByTestId("pull-dialog");
    fireEvent.change(within(dialog).getByTestId("pull-ref"), { target: { value: "bad name" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Pull" }));
    expect(within(dialog).getByRole("alert").textContent).toContain("spaces");
    expect(mockCalls("JobService.PullTemplate").length).toBe(0);
  });

  it("shows the error of a pull that cannot start", async () => {
    renderScreen();
    await loaded();
    mockState().daemonUp = false;
    fireEvent.click(screen.getByRole("button", { name: "Add a template" }));
    const dialog = screen.getByTestId("pull-dialog");
    fireEvent.change(within(dialog).getByTestId("pull-ref"), { target: { value: "ghcr.io/acme/tools:2" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Pull" }));
    await waitFor(() => expect(within(dialog).getByTestId("error-note").textContent).toContain("Cannot pull the template"));
    expect(within(dialog).getByTestId("error-note").dataset.code).toBe("unavailable");
    expect(screen.getByTestId("pull-dialog")).toBeTruthy();
  });

  it("builds an official template and shows the output", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Build a template" }));
    const dialog = screen.getByTestId("build-dialog");
    fireEvent.change(within(dialog).getByTestId("build-official"), { target: { value: "codex" } });
    fireEvent.change(within(dialog).getByTestId("build-args"), { target: { value: "VERSION=1.2\n\nMIRROR=https://example.com\n" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Build" }));
    await waitFor(() => expect(screen.queryByTestId("build-dialog")).toBeNull());
    expect(mockCalls("TemplateService.Build").map((c) => c.args)).toEqual([
      [{ context: "", dockerfile: "", tag: "", build_args: ["VERSION=1.2", "MIRROR=https://example.com"], official: "codex" }],
    ]);
    const out = screen.getByTestId("build-log");
    await waitFor(() => expect(within(out).getByTestId("build-log-text").textContent).toContain("Built codex"), { timeout: 3000 });
    expect(within(out).getByTestId("build-log-text").textContent).toBe(
      [
        "Step 1/3: FROM ghcr.io/itbm-labs/sandpit/base:1",
        "Step 2/3: RUN apt-get install -y ripgrep",
        "Step 3/3: COPY . /opt/tools",
        "Built codex",
      ].join("\n"),
    );
    await waitFor(() => expect(screen.getByTestId("build-row").dataset.state).toBe("succeeded"));
    expect(within(out).getByTestId("build-log-state").textContent).toBe("Done");
    expect(mockCalls("TemplateService.BuildLog").length).toBeGreaterThanOrEqual(1);
  });

  it("builds a folder with a tag, and refuses a folder build with no folder", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Build a template" }));
    const dialog = screen.getByTestId("build-dialog");
    fireEvent.click(within(dialog).getByTestId("build-source-folder"));
    const build = within(dialog).getByRole("button", { name: "Build" }) as HTMLButtonElement;
    expect(build.disabled).toBe(true);
    fireEvent.click(within(dialog).getByTestId("build-pick-folder"));
    await waitFor(() => expect(within(dialog).getByTestId("build-context").textContent).toBe("/home/dev/src/new-project"));
    expect((within(dialog).getByTestId("build-tag") as HTMLInputElement).value).toBe("new-project:1");
    fireEvent.click(within(dialog).getByTestId("build-pick-file"));
    await waitFor(() => expect(within(dialog).getByTestId("build-dockerfile").textContent).toBe("/home/dev/src/new-project/Dockerfile"));
    fireEvent.change(within(dialog).getByTestId("build-tag"), { target: { value: "tools:3" } });
    fireEvent.change(within(dialog).getByTestId("build-args"), { target: { value: "not an argument" } });
    expect(build.disabled).toBe(true);
    expect(within(dialog).getByRole("alert").textContent).toContain("KEY=VALUE");
    fireEvent.change(within(dialog).getByTestId("build-args"), { target: { value: "" } });
    expect(build.disabled).toBe(false);
    fireEvent.click(build);
    await waitFor(() => expect(screen.queryByTestId("build-dialog")).toBeNull());
    expect(mockCalls("AppService.PickFolder").map((c) => c.args)).toEqual([["Select the build folder"]]);
    expect(mockCalls("AppService.PickFile").map((c) => c.args)).toEqual([["Select the Dockerfile"]]);
    expect(mockCalls("TemplateService.Build").map((c) => c.args)).toEqual([
      [{ context: "/home/dev/src/new-project", dockerfile: "/home/dev/src/new-project/Dockerfile", tag: "tools:3", build_args: [], official: "" }],
    ]);
  });

  it("cancels a build", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Build a template" }));
    fireEvent.click(within(screen.getByTestId("build-dialog")).getByRole("button", { name: "Build" }));
    await waitFor(() => expect(screen.getByTestId("build-row").dataset.state).toBe("running"));
    fireEvent.click(screen.getByRole("button", { name: "Cancel the build of claude-code" }));
    await waitFor(() => expect(screen.getByTestId("build-row").dataset.state).toBe("cancelled"));
    expect(mockCalls("TemplateService.CancelBuild").length).toBe(1);
    expect(mockCalls("TemplateService.CancelBuild")[0].args[0]).toBe(screen.getByTestId("build-row").dataset.id);
  });

  it("joins the kept output and later events with no line twice", async () => {
    const st = mockState();
    st.builds.push({
      info: {
        id: "build-9",
        request: { context: "", dockerfile: "", tag: "", build_args: null, official: "gemini" },
        started_at: new Date().toISOString(),
        done: false,
        exit_code: 0,
        cancelled: false,
      },
      lines: ["line 0", "line 1", "line 2"],
    });
    renderScreen();
    await waitFor(() => expect(screen.getByTestId("build-row").dataset.id).toBe("build-9"));
    fireEvent.click(screen.getByRole("button", { name: "Show the output of gemini" }));
    const text = await screen.findByTestId("build-log-text");
    expect(text.textContent).toBe("line 0\nline 1\nline 2");
    // The event has a line that the log has already, and a new line.
    emit("sandpit:build", { id: "build-9", lines: ["line 2", "line 3"], first: 2, done: false, exit_code: 0 });
    await waitFor(() => expect(text.textContent).toBe("line 0\nline 1\nline 2\nline 3"));
    emit("sandpit:build", { id: "build-9", lines: [probes.script], first: 4, done: true, exit_code: 1, error: probes.img });
    await waitFor(() => expect(screen.getByTestId("build-row").dataset.state).toBe("failed"));
    expect(text.textContent).toContain(probes.script.slice(0, 10));
    expect(document.querySelector("script, img")).toBeNull();
    fireEvent.click(within(screen.getByTestId("build-log")).getByRole("button", { name: "Close" }));
    expect(screen.queryByTestId("build-log")).toBeNull();
  });

  it("saves a sandbox, with the stop and the paths to leave out", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Save a sandbox" }));
    const dialog = await screen.findByTestId("save-dialog");
    expect(mockCalls("SandboxService.List").length).toBe(1);
    const select = within(dialog).getByTestId("save-sandbox") as HTMLSelectElement;
    expect(select.value).toBe("sb-7f3a9c");
    expect((within(dialog).getByTestId("save-ref") as HTMLInputElement).value).toBe("claude-sandpit:1");
    // The sandbox runs: the save must stop it first. That is not an error.
    expect(within(dialog).getByTestId("save-stops").textContent).toContain("Sandpit stops it for the save, then starts it again.");
    expect(within(dialog).queryByRole("alert")).toBeNull();
    const save = within(dialog).getByRole("button", { name: "Stop and save" }) as HTMLButtonElement;
    expect((within(dialog).getByTestId("save-workspace") as HTMLInputElement).disabled).toBe(true);
    fireEvent.change(within(dialog).getByTestId("save-exclude"), { target: { value: "~/.cache\n/opt/big\n" } });
    expect(save.disabled).toBe(false);
    fireEvent.click(save);
    await waitFor(() => expect(screen.queryByTestId("save-dialog")).toBeNull());
    expect(mockCalls("TemplateService.Save").map((c) => c.args)).toEqual([
      [{ sandbox: "sb-7f3a9c", ref: "claude-sandpit:1", stop: true, include_workspace: false, exclude: ["~/.cache", "/opt/big"] }],
    ]);
    await waitFor(() => expect(screen.getAllByTestId("saved-row").map((r) => r.dataset.ref)).toEqual(["claude-sandpit:1"]));
    // The base is the template of the sandbox.
    expect(within(screen.getByTestId("saved-row")).getByTestId("saved-base").querySelector("[data-ref]")?.getAttribute("data-ref")).toBe("sandpit.invalid/claude-code:3f1c9a7be204");
    expect(screen.getByTestId("templates-note").textContent).toContain("Saved the sandbox claude-sandpit as claude-sandpit:1");
  });

  it("shows only the warnings that the save added", async () => {
    resetMock("demo", { opDelay: 300 });
    const sb = mockState().sandboxes.find((s) => s.id === "sb-c4e512")!;
    sb.warnings = ["An old warning of the sandbox."];
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Save a sandbox" }));
    const dialog = await screen.findByTestId("save-dialog");
    fireEvent.change(within(dialog).getByTestId("save-sandbox"), { target: { value: "sb-c4e512" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await screen.findByTestId("tpl-op");
    sb.warnings = [...sb.warnings, "The template does not have 1 entry <img src=x onerror=alert(1)>."];
    const box = await screen.findByTestId("templates-warnings", {}, { timeout: 3000 });
    expect(box.textContent).toContain("The template does not have 1 entry <img");
    expect(box.textContent).not.toContain("An old warning");
    expect(box.querySelector("img")).toBeNull();
    fireEvent.click(within(box).getByRole("button", { name: "Close the warnings" }));
    expect(screen.queryByTestId("templates-warnings")).toBeNull();
  });

  it("saves the workspace of a clone sandbox, and refuses bad paths", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Save a sandbox" }));
    const dialog = await screen.findByTestId("save-dialog");
    fireEvent.change(within(dialog).getByTestId("save-sandbox"), { target: { value: "sb-c4e512" } });
    expect((within(dialog).getByTestId("save-ref") as HTMLInputElement).value).toBe("gemini-docs:1");
    expect(within(dialog).queryByTestId("save-stops")).toBeNull();
    const ws = within(dialog).getByTestId("save-workspace") as HTMLInputElement;
    expect(ws.disabled).toBe(false);
    fireEvent.click(ws);
    fireEvent.change(within(dialog).getByTestId("save-exclude"), { target: { value: "relative/path" } });
    const save = within(dialog).getByRole("button", { name: "Save" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    expect(within(dialog).getByRole("alert").textContent).toContain("~/");
    fireEvent.change(within(dialog).getByTestId("save-exclude"), { target: { value: "" } });
    fireEvent.change(within(dialog).getByTestId("save-ref"), { target: { value: "docs-base:2" } });
    fireEvent.click(save);
    await waitFor(() => expect(screen.queryByTestId("save-dialog")).toBeNull());
    expect(mockCalls("TemplateService.Save").map((c) => c.args)).toEqual([
      [{ sandbox: "sb-c4e512", ref: "docs-base:2", stop: false, include_workspace: true, exclude: [] }],
    ]);
  });

  it("cancels a save", async () => {
    resetMock("demo", { opDelay: 5000 });
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Save a sandbox" }));
    const dialog = await screen.findByTestId("save-dialog");
    fireEvent.change(within(dialog).getByTestId("save-sandbox"), { target: { value: "sb-c4e512" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    const op = await screen.findByTestId("tpl-op");
    expect(op.dataset.kind).toBe("save");
    fireEvent.click(within(op).getByRole("button", { name: "Cancel the save of gemini-docs:1" }));
    await waitFor(() => expect(screen.queryByTestId("tpl-op")).toBeNull());
    expect(mockCalls("TemplateService.CancelSave").length).toBe(1);
    expect(mockCalls("TemplateService.CancelSave")[0].args[0]).toBe(mockCalls("SandboxService.Wait")[0].args[0]);
    expect(screen.getByTestId("templates-note").textContent).toContain("Cancelled the save of gemini-docs:1");
    expect(screen.queryAllByTestId("saved-row").length).toBe(0);
  });

  it("shows template data from the daemon only as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const { container } = renderScreen();
    await waitFor(() => expect(screen.getAllByTestId("template-row").length).toBeGreaterThan(0));
    expect(container.querySelector("img, iframe, script, svg, object, embed")).toBeNull();
    expect(container.textContent).toContain(probes.img.slice(0, 12));
  });
});

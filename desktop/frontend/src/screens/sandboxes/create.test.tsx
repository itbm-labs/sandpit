// The ways to a new sandbox on the Sandboxes screen: the dialog with the
// agent picker, the rows of the jobs, and the guide to the first sandbox.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { startDaemonWatch } from "../../lib/daemon.ts";
import { startEvents } from "../../lib/events.ts";
import { startJobs } from "../../lib/jobs.ts";
import { type api, JobService } from "../../lib/services.ts";
import { baseImage, officialRef } from "../../mock/data.ts";
import { mockCalls, mockState, resetMock } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import SandboxesScreen from "./index.tsx";
import { agentReadiness, Agents } from "./model.ts";

function renderScreen() {
  startEvents();
  startDaemonWatch();
  startJobs();
  return render(<SandboxesScreen params={{}} path="/sandboxes" />);
}

async function openDialog(): Promise<HTMLElement> {
  await waitFor(() => expect(screen.getAllByTestId("sandbox-row").length).toBe(4));
  const button = screen.getByRole("button", { name: "New sandbox" }) as HTMLButtonElement;
  await waitFor(() => expect(button.disabled).toBe(false));
  fireEvent.click(button);
  return screen.findByTestId("new-sandbox");
}

const card = (el: HTMLElement, agent: string) => within(el).getByTestId(`agent-${agent}`);

describe("New sandbox dialog", () => {
  it("shows which agents are ready, and what the first sandbox of the others needs", async () => {
    renderScreen();
    const dialog = await openDialog();
    await waitFor(() => expect(card(dialog, "claude").textContent).toContain("Ready"));
    expect(card(dialog, "codex").textContent).toContain("Ready");
    expect(card(dialog, "gemini").textContent).toContain("First build");
    expect(card(dialog, "shell").textContent).toContain("Ready");
    const radio = within(dialog).getByRole("radio", { name: /Claude Code/ }) as HTMLInputElement;
    expect(radio.checked).toBe(true);
    expect(document.activeElement).toBe(radio);
    expect(within(dialog).queryByTestId("agent-help")).toBeNull();
    fireEvent.click(within(dialog).getByRole("radio", { name: /Gemini CLI/ }));
    expect(within(dialog).getByTestId("agent-help").textContent).toContain("Sandpit builds the template of this agent");
  });

  it("starts a job and opens its page", async () => {
    renderScreen();
    const dialog = await openDialog();
    fireEvent.click(within(dialog).getByRole("radio", { name: /Codex CLI/ }));
    fireEvent.change(within(dialog).getByLabelText("Workspace folder"), { target: { value: " /home/dev/src/api " } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Create" }));
    await waitFor(() => expect(window.location.hash).toMatch(/^#\/jobs\/job-/));
    expect(screen.queryByTestId("new-sandbox")).toBeNull();
    expect(mockCalls("JobService.CreateSandbox").map((c) => c.args)).toEqual([[{ agent: "codex", mode: "direct", start: true, workspace: "/home/dev/src/api" }]]);
  });

  it("keeps the dialog and its values after a mistake", async () => {
    renderScreen();
    const dialog = await openDialog();
    fireEvent.change(within(dialog).getByLabelText("Workspace folder"), { target: { value: "/home/dev/src/api" } });
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "codex-webapp" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Create" }));
    const note = await within(dialog).findByTestId("error-note");
    expect(note.dataset.code).toBe("conflict");
    expect((within(dialog).getByLabelText("Workspace folder") as HTMLInputElement).value).toBe("/home/dev/src/api");
    expect(mockState().jobs).toEqual([]);
  });
});

describe("the readiness of an agent", () => {
  const list = (over: object) => ({ base_image: baseImage, base_ready: false, agents: [{ agent: "claude", ref: officialRef("claude-code"), official: "claude-code", state: "build" as never }], ...over });

  it("tells about the download of the base image", () => {
    expect(agentReadiness(list({}), "claude")).toMatchObject({ badge: "First download", style: "info" });
    expect(agentReadiness(list({}), "claude")?.help).toContain("(about 1.5 GB)");
    // The size of another base image is not known.
    expect(agentReadiness(list({ base_image: "registry.example/base:2" }), "claude")?.help).not.toContain("GB");
    expect(agentReadiness(list({ base_ready: true }), "claude")?.badge).toBe("First build");
  });

  it("gives no state when the daemon tells none", () => {
    expect(agentReadiness(null, "claude")).toBeNull();
    expect(agentReadiness(list({ agents: null }), "claude")).toBeNull();
    expect(agentReadiness(list({ agents: [{ agent: "claude", ref: "", state: "new-state" as never }] }), "claude")).toBeNull();
    expect(agentReadiness(list({ agents: [{ agent: "claude", ref: "", state: "unavailable" as never }] }), "claude")?.badge).toBe("Not available");
  });
});

describe("the jobs in the table", () => {
  const create = (agent: string) => act(async () => void (await JobService.CreateSandbox({ agent, workspace: "/home/dev/src/api", mode: "direct" as api.WorkspaceMode })));

  it("shows a job before the daemon has the sandbox, and cancels it", async () => {
    mockState().jobHold = "build";
    renderScreen();
    await waitFor(() => expect(screen.getAllByTestId("sandbox-row").length).toBe(4));
    await create("gemini");
    const row = await screen.findByTestId("job-row");
    expect(row.textContent).toContain("gemini-api");
    await waitFor(() => expect(within(row).getByTestId("job-state").textContent).toBe("BuildingStep 2 of 4"));
    expect(within(row).getByRole("link").getAttribute("href")).toMatch(/^#\/jobs\/job-/);
    fireEvent.click(within(row).getByRole("button", { name: "Cancel the new sandbox gemini-api" }));
    await waitFor(() => expect(screen.queryByTestId("job-row")).toBeNull());
    expect(screen.getAllByTestId("sandbox-row").length).toBe(4);
  });

  it("shows the progress in the row of the sandbox when the daemon has it", async () => {
    mockState().jobHold = "create";
    renderScreen();
    await waitFor(() => expect(screen.getAllByTestId("sandbox-row").length).toBe(4));
    await create("claude");
    await waitFor(() => expect(screen.getAllByTestId("sandbox-row").length).toBe(5));
    const row = screen.getAllByTestId("sandbox-row").find((r) => r.textContent?.includes("claude-api")) as HTMLElement;
    expect(within(row).getByTestId("job-state").textContent).toContain("Creating");
    expect(within(row).getByRole("button", { name: "Cancel the new sandbox claude-api" })).toBeTruthy();
    expect(screen.queryByTestId("job-row")).toBeNull();
    mockState().jobHold = "";
    await waitFor(() => expect(within(row).getByRole("button", { name: "Stop claude-api" })).toBeTruthy());
  });

  it("keeps a failed job in the table with its error, Try again and Close", async () => {
    mockState().jobError = { phase: "create", code: "internal", message: `no space ${probes.img}`, hint: "" };
    const { container } = renderScreen();
    await waitFor(() => expect(screen.getAllByTestId("sandbox-row").length).toBe(4));
    await create("claude");
    const row = await screen.findByTestId("job-row");
    await waitFor(() => expect(row.dataset.state).toBe("failed"));
    expect(row.textContent).toContain("Not created");
    expect(row.textContent).toContain("no space");
    expect(container.querySelector("img")).toBeNull();
    fireEvent.click(within(row).getByRole("button", { name: "Remove claude-api from the list" }));
    expect(screen.queryByTestId("job-row")).toBeNull();
    await waitFor(() => expect(mockCalls("JobService.Dismiss")).toHaveLength(1));

    mockState().jobError = { phase: "create", code: "internal", message: "again", hint: "" };
    await create("claude");
    const next = await screen.findByTestId("job-row");
    fireEvent.click(await within(next).findByRole("button", { name: "Try to create claude-api again" }));
    await waitFor(() => expect(window.location.hash).toMatch(/^#\/jobs\/job-/));
  });
});

describe("the guide to the first sandbox", () => {
  const setup = async () => {
    renderScreen();
    return screen.findByTestId("setup");
  };

  it("takes a new user from the check of the computer to the job", async () => {
    resetMock("empty", { opDelay: 0 });
    const el = await setup();
    expect(screen.queryByTestId("sandboxes-table")).toBeNull();
    expect(within(el).getAllByRole("heading", { level: 2 }).map((h) => h.textContent)).toEqual(["Check this computer", "Select an agent", "Sign in", "Select a folder"]);
    await waitFor(() => expect(within(el).getByTestId("setup-check").textContent).toBe("This computer is ready, with 1 warning."));
    // Only the problems show, with what to do.
    expect(within(el).getAllByTestId("setup-problem").map((p) => p.textContent)).toEqual([
      "Warning/dev/kvm is not available.Turn on virtualisation in the firmware settings.",
    ]);
    expect(card(el, "claude").textContent).toContain("First download");
    await waitFor(() => expect(within(el).getByTestId("setup-secret").textContent).toBe("Claude Code needs an account or an API key of Anthropic."));
    const create = within(el).getByTestId("setup-create") as HTMLButtonElement;
    expect(create.disabled).toBe(true);
    fireEvent.click(within(el).getByRole("button", { name: "Select…" }));
    await waitFor(() => expect(create.disabled).toBe(false));
    fireEvent.click(create);
    await waitFor(() => expect(window.location.hash).toMatch(/^#\/jobs\/job-/));
    expect(mockCalls("JobService.CreateSandbox").map((c) => c.args)).toEqual([[{ agent: "claude", mode: "direct", start: true, workspace: "/home/dev/src/new-project" }]]);
    expect(mockState().jobs[0].phases).toEqual(["download", "build", "create"]);
  });

  it("sets the key of the agent, and never shows it", async () => {
    resetMock("empty", { opDelay: 0 });
    const el = await setup();
    await within(el).findByRole("button", { name: "Sign in to Anthropic" });
    fireEvent.click(within(el).getByRole("button", { name: "Set an API key" }));
    const dialog = screen.getByRole("dialog");
    const field = within(dialog).getByTestId("secret-value") as HTMLInputElement;
    field.value = "sk-test-0123456789";
    fireEvent.input(field);
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(within(el).getByTestId("setup-secret").textContent).toBe("Sandpit has a key for Anthropic."));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.body.textContent).not.toContain("sk-test");
  });

  it("asks for the model provider of an agent that works with many", async () => {
    resetMock("empty", { opDelay: 0 });
    const el = await setup();
    fireEvent.click(within(el).getByRole("radio", { name: /OpenCode/ }));
    const select = (await within(el).findByTestId("setup-service")) as HTMLSelectElement;
    expect([...select.options].map((o) => o.text)).toEqual(["Anthropic", "OpenAI"]);
    fireEvent.change(select, { target: { value: "openai" } });
    expect(within(el).getByTestId("setup-secret").textContent).toBe("OpenCode needs an account or an API key of OpenAI.");
    fireEvent.click(within(el).getByRole("radio", { name: /Shell/ }));
    expect(within(el).getByTestId("setup-step-secret").textContent).toContain("The shell needs no sign-in.");
  });

  it("shows a failed check, and checks again", async () => {
    resetMock("empty", { opDelay: 0 });
    mockState().doctor = [{ name: "runsc", status: "fail", message: "runsc is not installed.", hint: "Install runsc." }];
    const el = await setup();
    await waitFor(() => expect(within(el).getByTestId("setup-check").textContent).toBe("1 check failed. Correct it before you make a sandbox."));
    mockState().doctor = [{ name: "runsc", status: "ok", message: "runsc is installed." }];
    fireEvent.click(within(el).getByRole("button", { name: "Check again" }));
    await waitFor(() => expect(within(el).getByTestId("setup-check").textContent).toBe("This computer is ready."));
    expect(within(el).queryByTestId("setup-problem")).toBeNull();
  });

  it("keeps the values after an error of the daemon", async () => {
    resetMock("empty", { opDelay: 0 });
    const el = await setup();
    fireEvent.change(within(el).getByLabelText("Workspace folder"), { target: { value: "/home/dev/src/api" } });
    mockState().daemonUp = false;
    fireEvent.click(within(el).getByTestId("setup-create"));
    expect((await within(el).findByTestId("error-note")).textContent).toContain("Cannot create the sandbox");
    expect((within(el).getByLabelText("Workspace folder") as HTMLInputElement).value).toBe("/home/dev/src/api");
  });

  it("has a card for each agent of the picker", () => {
    expect(Agents.map((a) => a.name)).toContain("claude");
    expect(new Set(Agents.map((a) => a.name)).size).toBe(Agents.length);
  });
});

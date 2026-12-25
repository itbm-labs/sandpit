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
import { emit } from "../../mock/runtime.ts";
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

const type = (el: HTMLElement, label: string, value: string) => fireEvent.change(within(el).getByLabelText(label), { target: { value } });

/** describedBy returns the texts that a screen reader reads with a control. */
const describedBy = (el: Element) =>
  (el.getAttribute("aria-describedby") ?? "")
    .split(" ")
    .filter(Boolean)
    .map((id) => document.getElementById(id)?.textContent ?? `(no element ${id})`)
    .join(" ");

const commandText = (dialog: HTMLElement) => (dialog.querySelector("#ns-command") as HTMLTextAreaElement).value;

const card = (el: HTMLElement, agent: string) => within(el).getByTestId(`agent-${agent}`);

describe("New sandbox dialog", () => {
  it("shows which agents are ready, and what the first sandbox of the others needs", async () => {
    renderScreen();
    const dialog = await openDialog();
    await waitFor(() => expect(card(dialog, "claude").textContent).toContain("Ready"));
    expect(card(dialog, "claude").textContent).toContain("Anthropic · 2.1.0");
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
    expect(mockCalls("JobService.CreateSandbox").map((c) => c.args)).toEqual([[{ agent: "codex", mode: "direct", start: true, workspace: "/home/dev/src/api" }, ""]]);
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

  it("goes to the first mistake, and starts nothing", async () => {
    renderScreen();
    const dialog = await openDialog();
    const folder = within(dialog).getByLabelText("Workspace folder") as HTMLInputElement;
    const create = within(dialog).getByRole("button", { name: "Create" }) as HTMLButtonElement;
    expect(create.disabled).toBe(false);
    expect(dialog.textContent).not.toContain("Select the workspace folder.");
    fireEvent.click(create);
    await waitFor(() => expect(document.activeElement).toBe(folder));
    expect(describedBy(folder)).toContain("Select the workspace folder.");
    expect(folder.getAttribute("aria-invalid")).toBe("true");

    // A mistake in the closed section opens it.
    type(dialog, "Workspace folder", "~/src/api");
    type(dialog, "CPUs", "99");
    expect((within(dialog).getByTestId("advanced") as HTMLDetailsElement).open).toBe(false);
    fireEvent.click(create);
    const cpus = within(dialog).getByLabelText("CPUs");
    await waitFor(() => expect(document.activeElement).toBe(cpus));
    expect((within(dialog).getByTestId("advanced") as HTMLDetailsElement).open).toBe(true);
    expect(describedBy(cpus)).toBe("This computer has 8 CPUs.");
    expect(mockCalls("JobService.CreateSandbox")).toEqual([]);
  });

  it("shows a mistake when the user leaves the field", async () => {
    renderScreen();
    const dialog = await openDialog();
    const name = within(dialog).getByLabelText("Name");
    type(dialog, "Name", "my box");
    expect(describedBy(name)).not.toContain("Use only letters");
    fireEvent.blur(name);
    expect(describedBy(name)).toContain("Use only letters, digits, hyphens and periods.");
    type(dialog, "Name", "my-box");
    expect(name.getAttribute("aria-invalid")).toBeNull();
  });

  it("sends the options of the Advanced section", async () => {
    renderScreen();
    const dialog = await openDialog();
    const d = within(dialog);
    type(dialog, "Workspace folder", "~/src/api");
    type(dialog, "Template", "ghcr.io/acme/agent:1");
    type(dialog, "CPUs", "2");
    type(dialog, "Memory", "4g");
    type(dialog, "Disk", "20g");
    type(dialog, "Environment variables", "NODE_ENV=test\nDEBUG=1");
    type(dialog, "Agent arguments", "--continue 'one two'");
    await waitFor(() => expect(d.getByLabelText("Your own configuration of the agent")).toBeTruthy());
    type(dialog, "Your own configuration of the agent", "share");
    fireEvent.click(d.getByRole("button", { name: "Add a folder", hidden: true }));
    type(dialog, "Folder 1", "~/docs");
    type(dialog, "Path of folder 1 in the sandbox", "/docs");
    fireEvent.click(d.getByRole("button", { name: "Add a folder", hidden: true }));
    fireEvent.click(d.getByRole("button", { name: "Select folder 2", hidden: true }));
    await waitFor(() => expect((d.getByLabelText("Folder 2") as HTMLInputElement).value).toBe("/home/dev/src/new-project"));
    fireEvent.click(d.getByLabelText("Folder 2 is read-only"));
    type(dialog, "Shadow folders", "node_modules");
    type(dialog, "New Git worktree branch", "feature/login");
    fireEvent.change(d.getByLabelText("Network"), { target: { value: "deny-all" } });
    fireEvent.click(d.getByLabelText("Let the agent sign with SSH keys of this computer"));
    fireEvent.click(d.getByLabelText(/^deploy/));
    fireEvent.click(d.getByLabelText("Give the agent the MCP servers of Sandpit"));
    expect(d.getByTestId("advanced-changed").textContent).toBe("(13 changed)");
    fireEvent.click(d.getByRole("button", { name: "Create" }));
    await waitFor(() => expect(window.location.hash).toMatch(/^#\/jobs\/job-/));
    expect(mockCalls("JobService.CreateSandbox").map((c) => c.args)).toEqual([
      [
        {
          agent: "claude",
          mode: "direct",
          start: true,
          workspace: "~/src/api",
          template: "ghcr.io/acme/agent:1",
          resources: { cpus: 2, memory_bytes: 4 * 1024 ** 3, disk_bytes: 20 * 1024 ** 3 },
          env: { NODE_ENV: "test", DEBUG: "1" },
          agent_args: ["--continue", "one two"],
          agent_config: true,
          mounts: [
            { source: "~/docs", destination: "/docs", read_only: true },
            { source: "/home/dev/src/new-project", destination: "" },
          ],
          shadows: ["node_modules"],
          worktree: "feature/login",
          ssh_agent: { enabled: true, keys: ["SHA256:Zk81mNw4Rs"], confirm: true },
          mcp: false,
        },
        "deny-all",
      ],
    ]);
  });

  it("shows only the options of the mode", async () => {
    renderScreen();
    const dialog = await openDialog();
    const d = within(dialog);
    expect(d.getByLabelText("Shadow folders")).toBeTruthy();
    fireEvent.click(d.getByRole("button", { name: "Add a folder", hidden: true }));
    fireEvent.change(d.getByLabelText("Mode"), { target: { value: "review" } });
    const ro = d.getByLabelText("Folder 1 is read-only") as HTMLInputElement;
    expect([ro.checked, ro.disabled]).toEqual([true, true]);
    fireEvent.change(d.getByLabelText("Mode"), { target: { value: "clone" } });
    expect(d.queryByLabelText("Shadow folders")).toBeNull();
    expect(d.queryByLabelText("New Git worktree branch")).toBeNull();
    fireEvent.change(d.getByLabelText("Mode"), { target: { value: "mountless" } });
    expect(d.queryByLabelText("Workspace folder")).toBeNull();
  });

  it("tells why there are no SSH keys, no MCP servers and no templates", async () => {
    mockState().info.ssh_agent = { available: false, error: probes.img };
    mockState().settings.mcp_gateway = false;
    renderScreen();
    const dialog = await openDialog();
    const ssh = within(dialog).getByLabelText("Let the agent sign with SSH keys of this computer") as HTMLInputElement;
    await waitFor(() => expect(ssh.disabled).toBe(true));
    await waitFor(() => expect(dialog.textContent).toContain("The daemon finds no SSH agent."));
    expect(dialog.querySelector("img")).toBeNull();
    const mcp = within(dialog).getByLabelText("Give the agent the MCP servers of Sandpit") as HTMLInputElement;
    await waitFor(() => expect([mcp.checked, mcp.disabled]).toEqual([false, true]));
    // The setting of the daemon is not a choice of the user.
    expect(within(dialog).queryByTestId("advanced-changed")).toBeNull();
  });

  it("tells about a folder that does not fit, and offers the last folders", async () => {
    renderScreen();
    const dialog = await openDialog();
    const d = within(dialog);
    const folder = d.getByLabelText("Workspace folder") as HTMLInputElement;
    type(dialog, "Workspace folder", "~/src/webapp/web");
    const use = await d.findByRole("button", { name: "Use /home/dev/src/webapp" });
    expect(describedBy(folder)).toContain("Git does not work in the sandbox");
    fireEvent.click(use);
    expect(folder.value).toBe("/home/dev/src/webapp");
    await waitFor(() => expect(describedBy(folder)).toBe(""));

    type(dialog, "Workspace folder", "~");
    await waitFor(() => expect(describedBy(folder)).toContain("This is your home folder."));

    mockState().folders["/home/dev/gone"] = { state: "missing" as never, repo: "" };
    type(dialog, "Workspace folder", "/home/dev/gone");
    await waitFor(() => expect(describedBy(folder)).toContain("This folder does not exist."));

    fireEvent.click(d.getByRole("button", { name: "Recent folders" }));
    const items = screen.getAllByRole("menuitem");
    expect(items.map((i) => i.textContent)).toEqual(["/home/dev/src/new-project", "/home/dev/src/sandpit", "/home/dev/src/webapp", "/home/dev/src/docs"]);
    fireEvent.click(items[2]);
    expect(folder.value).toBe("/home/dev/src/webapp");
    expect(document.activeElement).toBe(d.getByRole("button", { name: "Recent folders" }));
  });

  it("tells when the daemon has the sandbox already", async () => {
    renderScreen();
    const dialog = await openDialog();
    const name = within(dialog).getByLabelText("Name");
    type(dialog, "Workspace folder", "/home/dev/src/sandpit/");
    await waitFor(() => expect(describedBy(name)).toContain("The sandbox claude-sandpit has this agent, folder and mode. Create opens it."));
    type(dialog, "Name", "codex-webapp");
    expect(describedBy(name)).toContain("A sandbox has this name already.");
    type(dialog, "Name", "other");
    expect(describedBy(name)).toBe("Leave the name empty to use the default name.");
    // The daemon has the absolute path of the folder.
    type(dialog, "Name", "");
    type(dialog, "Workspace folder", "~/src/sandpit");
    await waitFor(() => expect(describedBy(name)).toContain("Create opens it."));
  });

  it("shows the default name after the folder, and tells when another sandbox has it", async () => {
    mockState().sandboxes[0].name = "claude-api";
    renderScreen();
    const dialog = await openDialog();
    const name = within(dialog).getByLabelText("Name") as HTMLInputElement;
    expect(name.placeholder).toBe("");
    type(dialog, "Workspace folder", "~/src/new");
    expect(name.placeholder).toBe("claude-new");
    expect(describedBy(name)).toBe("Leave the name empty to use the default name.");
    type(dialog, "Workspace folder", "/srv/api");
    expect(name.placeholder).toBe("claude-api");
    expect(describedBy(name)).toContain("Another sandbox has the name claude-api, so Sandpit adds a suffix to it.");
    // The commands need the name for the rule, so they take a free one.
    fireEvent.change(within(dialog).getByLabelText("Network"), { target: { value: "deny-all" } });
    expect(commandText(dialog)).toContain("--name claude-api-2 --no-start &&\n");
    fireEvent.change(within(dialog).getByLabelText("Mode"), { target: { value: "mountless" } });
    expect(name.placeholder).toBe("claude-mountless");
  });

  it("copies the command of the CLI", async () => {
    mockState().computer.host = "unix:///run/x.sock";
    renderScreen();
    const dialog = await openDialog();
    const fold = within(dialog).getByTestId("cli-command");
    expect(fold.textContent).toContain("Select a workspace folder to see the command.");
    type(dialog, "Workspace folder", "~/src/api");
    expect(commandText(dialog)).toBe("sandpit --host unix:///run/x.sock create claude ~/src/api");
    type(dialog, "CPUs", "x");
    expect(fold.textContent).toContain("Correct the marked fields to see the command.");
    type(dialog, "CPUs", "3");

    const taken: string[] = [];
    let works = true;
    const box = () => within(dialog).getByLabelText(/^Run this command/) as HTMLTextAreaElement;
    const doc = document as unknown as { execCommand?: (c: string) => boolean };
    doc.execCommand = (c) => {
      taken.push(c, box().value.slice(box().selectionStart, box().selectionEnd));
      return works;
    };
    try {
      const copy = within(dialog).getByRole("button", { name: "Copy", hidden: true });
      fireEvent.click(copy);
      expect(taken).toEqual(["copy", "sandpit --host unix:///run/x.sock create claude ~/src/api --cpus 3"]);
      expect(fold.textContent).toContain("The command is in the clipboard.");
      // Another command is not in the clipboard.
      type(dialog, "CPUs", "4");
      expect(fold.textContent).not.toContain("in the clipboard");
      works = false;
      fireEvent.click(copy);
      expect(fold.textContent).toContain("It is selected: press Ctrl+C.");
      expect(document.activeElement).toBe(box());
    } finally {
      delete doc.execCommand;
    }
  });

  it("shows the sign-in of the agent, and a sign-in does not send the form", async () => {
    mockState().secrets = [];
    renderScreen();
    const dialog = await openDialog();
    const d = within(dialog);
    type(dialog, "Workspace folder", "~/src/api");
    await waitFor(() => expect(d.getByTestId("ns-secret").textContent).toBe("Claude Code needs an account or an API key of Anthropic."));
    expect(d.getByRole("button", { name: "Sign in to Anthropic" })).toBeTruthy();
    fireEvent.click(d.getByRole("button", { name: "Set an API key" }));
    const key = screen.getAllByRole("dialog").find((x) => x !== dialog) as HTMLElement;
    const field = within(key).getByTestId("secret-value") as HTMLInputElement;
    field.value = "sk-test-0123456789";
    fireEvent.input(field);
    fireEvent.click(within(key).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(d.getByTestId("ns-secret").textContent).toBe("Sandpit has a key for Anthropic."));
    expect((d.getByLabelText("Workspace folder") as HTMLInputElement).value).toBe("~/src/api");
    expect(mockCalls("JobService.CreateSandbox")).toEqual([]);
    fireEvent.click(d.getByRole("radio", { name: /Shell/ }));
    expect(d.queryByTestId("ns-secret")).toBeNull();
  });

  it("shows no probe as HTML", async () => {
    resetMock("xss", { opDelay: 0 });
    const { container } = renderScreen();
    const dialog = await openDialog();
    const d = within(dialog);
    fireEvent.click(d.getByLabelText("Let the agent sign with SSH keys of this computer"));
    await waitFor(() => expect(within(d.getByTestId("ssh-keys")).getAllByRole("checkbox", { hidden: true })).toHaveLength(2));
    type(dialog, "Workspace folder", "/home/dev/part");
    await d.findByRole("button", { name: /^Use / });
    await waitFor(() => expect((d.getByRole("button", { name: "Recent folders" }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(d.getByRole("button", { name: "Recent folders" }));
    expect(screen.getAllByRole("menuitem")[0].textContent).toContain("<img");
    for (const el of [container, document.body]) {
      expect(el.querySelector("img, iframe, script")).toBeNull();
    }
    expect(document.body.textContent).not.toMatch(/[\u202a-\u202e\u2066-\u2069]/);
  });
});

describe("the readiness of an agent", () => {
  const list = (over: object) => ({ base_image: baseImage, base_ready: false, agents: [{ agent: "claude", ref: officialRef("claude-code"), official: "claude-code", state: "build" as never }], ...over });

  it("tells about the download of the base image", () => {
    expect(agentReadiness(list({}), "claude")).toMatchObject({ badge: "First download", style: "info" });
    expect(agentReadiness(list({}), "claude")?.help).toContain("(about 1.5 GB)");
    expect(agentReadiness(list({ base_image: `${baseImage}-docker` }), "claude")?.help).toContain("(about 260 MB)");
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
  const create = (agent: string) => act(async () => void (await JobService.CreateSandbox({ agent, workspace: "/home/dev/src/api", mode: "direct" as api.WorkspaceMode }, "" as never)));

  it("shows a job from the build of the template on, and cancels it", async () => {
    mockState().jobHold = "build";
    renderScreen();
    await waitFor(() => expect(screen.getAllByTestId("sandbox-row").length).toBe(4));
    await create("gemini");
    // The daemon has the sandbox from the start.
    await waitFor(() => expect(screen.getAllByTestId("sandbox-row").length).toBe(5));
    const row = screen.getAllByTestId("sandbox-row").find((r) => r.textContent?.includes("gemini-api")) as HTMLElement;
    await waitFor(() => expect(within(row).getByTestId("job-state").textContent).toBe("Building"));
    fireEvent.click(within(row).getByRole("button", { name: "Cancel the new sandbox gemini-api" }));
    await waitFor(() => expect(screen.getAllByTestId("sandbox-row").length).toBe(4));
    expect(screen.queryByTestId("job-row")).toBeNull();
  });

  it("shows a job whose sandbox is not in the list yet", async () => {
    renderScreen();
    await waitFor(() => expect(screen.getAllByTestId("sandbox-row").length).toBe(4));
    act(() =>
      emit("sandpit:job", { id: "job-9", rev: 1, kind: "sandbox", state: "running", phases: ["download", "create"], phase: "download", done_bytes: 1 << 20, total_bytes: 2 << 20, agent: "gemini", folder: "/home/dev/src/api", sandbox: "sb-new" }),
    );
    const row = await screen.findByTestId("job-row");
    expect(row.textContent).toContain("gemini-api");
    expect(within(row).getByTestId("job-state").textContent).toBe("Downloading1.00 MiB of 2.00 MiB (50 %)");
    expect(within(row).getByRole("link").getAttribute("href")).toMatch(/^#\/jobs\/job-9$/);
    expect(within(row).getByRole("button", { name: "Cancel the new sandbox gemini-api" })).toBeTruthy();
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
      "Warningkvm: /dev/kvm is not available.Turn on virtualisation in the firmware settings.",
    ]);
    expect(card(el, "claude").textContent).toContain("First download");
    await waitFor(() => expect(within(el).getByTestId("setup-secret").textContent).toBe("Claude Code needs an account or an API key of Anthropic."));
    const create = within(el).getByTestId("setup-create") as HTMLButtonElement;
    expect(create.disabled).toBe(true);
    fireEvent.click(within(el).getByRole("button", { name: "Select…" }));
    await waitFor(() => expect(create.disabled).toBe(false));
    fireEvent.click(create);
    await waitFor(() => expect(window.location.hash).toMatch(/^#\/jobs\/job-/));
    expect(mockCalls("JobService.CreateSandbox").map((c) => c.args)).toEqual([[{ agent: "claude", mode: "direct", start: true, workspace: "/home/dev/src/new-project" }, ""]]);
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

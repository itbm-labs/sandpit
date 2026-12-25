// The Settings tab and the "Save as template" dialog against the mock
// services.

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { api } from "../../lib/services.ts";
import { mockCalls, mockState, resetMock } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import { MaxExcludes, parseExcludes } from "./SaveTemplateDialog.tsx";
import { SettingsTab } from "./SettingsTab.tsx";

function sandbox(id: string): api.Sandbox {
  const sb = mockState().sandboxes.find((s) => s.id === id);
  if (!sb) {
    throw new Error(`no sandbox ${id}`);
  }
  return JSON.parse(JSON.stringify(sb)) as api.Sandbox;
}

function renderTab(id = "sb-7f3a9c", handlers: Partial<{ onStart: () => void; onStop: () => void; onRemove: () => void }> = {}) {
  return render(
    <SettingsTab
      sandbox={sandbox(id)}
      busy=""
      onStart={handlers.onStart ?? (() => undefined)}
      onStop={handlers.onStop ?? (() => undefined)}
      onRemove={handlers.onRemove ?? (() => undefined)}
    />,
  );
}

describe("Settings tab", () => {
  it("shows the details of the sandbox", () => {
    renderTab();
    const details = screen.getByTestId("sandbox-details");
    expect(details.textContent).toContain("claude-sandpit");
    expect(details.textContent).toContain("sb-7f3a9c");
    expect(details.textContent).toContain("/home/dev/src/sandpit");
    expect(details.textContent).toContain("4 CPUs, 8.00 GiB memory, 64.0 GiB disk");
  });

  it("shows the work in a clone, the worktree and who else writes to the folder", () => {
    const sb = mockState().sandboxes.find((s) => s.id === "sb-c4e512");
    if (!sb) {
      throw new Error("no sandbox");
    }
    sb.worktree = { branch: probes.img, new_branch: false, repository: "/home/dev/src/main" };
    sb.shared_with = ["one", "two"];
    const now = new Date().toISOString();
    sb.guard = {
      open: 7,
      alerts: [
        {
          id: "g-1a2b3c4d",
          sandbox_id: sb.id,
          sandbox: sb.name,
          kind: "git-hook-restored",
          action: "removed",
          message: "Removed the hook " + probes.img,
          state: "open",
          restorable: true,
          first_at: now,
          last_at: now,
          count: 1,
        },
      ],
    };
    const { container } = renderTab("sb-c4e512");
    expect(screen.getByTestId("sandbox-clone-work").textContent).toContain("2 commits, 1 file");
    expect(screen.getByTestId("sandbox-shared").textContent).toContain("one, two");
    expect(screen.getByTestId("sandbox-alerts").textContent).toContain("Removed the hook " + probes.img);
    expect(screen.getByTestId("sandbox-alerts").textContent).toContain("7 open");
    const details = screen.getByTestId("sandbox-details").textContent;
    expect(details).toContain("https://github.com/acme/docs.git");
    expect(details).toContain("/home/dev/src/main");
    expect(container.querySelector("img")).toBeNull();
  });

  it("lists, publishes and removes ports", async () => {
    renderTab();
    await waitFor(() => expect(screen.getAllByTestId("port-row").length).toBe(1));
    expect(screen.getByTestId("port-row").textContent).toContain("127.0.0.1:3000");
    fireEvent.change(screen.getByLabelText("Guest port"), { target: { value: "8080" } });
    fireEvent.click(screen.getByRole("button", { name: "Publish" }));
    await waitFor(() => expect(screen.getAllByTestId("port-row").length).toBe(2));
    expect(mockCalls("SandboxService.PublishPort").map((c) => c.args)).toEqual([
      ["sb-7f3a9c", { guest_port: 8080, host_port: 8080, protocol: "tcp", host_ip: "127.0.0.1" }],
    ]);
    fireEvent.click(screen.getByRole("button", { name: "Remove port 3000" }));
    await waitFor(() => expect(screen.getAllByTestId("port-row").length).toBe(1));
    expect(mockCalls("SandboxService.UnpublishPort").map((c) => c.args)).toEqual([["sb-7f3a9c", "127.0.0.1", 3000]]);
  });

  it("warns before it publishes a port on an address that is not a loopback address", async () => {
    renderTab();
    expect(screen.queryByTestId("port-open-warning")).toBeNull();
    fireEvent.change(screen.getByLabelText("Host address"), { target: { value: "0.0.0.0" } });
    expect(screen.getByTestId("port-open-warning")).toBeTruthy();
    fireEvent.change(screen.getByLabelText("Host address"), { target: { value: "not an address" } });
    fireEvent.change(screen.getByLabelText("Guest port"), { target: { value: "80" } });
    expect((screen.getByRole("button", { name: "Publish" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(screen.getByLabelText("Guest port"), { target: { value: "99999" } });
    fireEvent.change(screen.getByLabelText("Host address"), { target: { value: "127.0.0.1" } });
    expect(screen.getByText("The guest port must be from 1 to 65535.")).toBeTruthy();
  });

  it("lists the rules of the sandbox and removes one", async () => {
    renderTab();
    await waitFor(() => expect(screen.getAllByTestId("sandbox-rule").length).toBe(1));
    const row = screen.getByTestId("sandbox-rule");
    expect(row.textContent).toContain("pypi.org");
    expect(row.textContent).toContain("Approval");
    fireEvent.click(within(row).getByRole("button", { name: "Remove the rule rule-5" }));
    await waitFor(() => expect(screen.queryAllByTestId("sandbox-rule").length).toBe(0));
    expect(mockCalls("NetworkService.RemoveRule").map((c) => c.args)).toEqual([["rule-5"]]);
  });

  it("does not offer to remove a rule of the template", async () => {
    mockState().rules.push({
      id: "t-1",
      kind: "network" as api.RuleKind,
      decision: "allow" as api.RuleDecision,
      hosts: ["registry.example.com"],
      sandbox: "claude-sandpit",
      source: "template" as api.PolicyRuleSource,
    });
    renderTab();
    await waitFor(() => expect(screen.getAllByTestId("sandbox-rule").length).toBe(2));
    const button = screen.getByRole("button", { name: "Remove the rule t-1" }) as HTMLButtonElement;
    expect(button.disabled).toBe(true);
    expect(button.title).toContain("template");
  });

  it("lists the secrets of the sandbox scope, with no values", async () => {
    mockState().secrets.push({ scope: "claude-sandpit", name: "deploy-token", kind: "custom" as api.SecretKind, env: ["DEPLOY_TOKEN"], hosts: ["deploy.example.com"] });
    renderTab();
    await waitFor(() => expect(screen.getAllByTestId("sandbox-secret").length).toBe(1));
    expect(screen.getByTestId("sandbox-secret").textContent).toContain("deploy-token");
    expect(screen.getByTestId("sandbox-secret").textContent).toContain("DEPLOY_TOKEN");
    expect(screen.getByTestId("sandbox-services").textContent).toContain("anthropic, github");
  });

  it("runs Stop and Remove through the screen", () => {
    const onStop = vi.fn();
    const onRemove = vi.fn();
    renderTab("sb-7f3a9c", { onStop, onRemove });
    fireEvent.click(screen.getByTestId("settings-stop"));
    fireEvent.click(screen.getByTestId("settings-remove"));
    expect(onStop).toHaveBeenCalledTimes(1);
    expect(onRemove).toHaveBeenCalledTimes(1);
  });

  it("offers Start for a stopped sandbox", () => {
    const onStart = vi.fn();
    renderTab("sb-c4e512", { onStart });
    fireEvent.click(screen.getByTestId("settings-start"));
    expect(onStart).toHaveBeenCalledTimes(1);
  });

  it("saves the sandbox as a template and waits for the end", async () => {
    renderTab("sb-c4e512");
    fireEvent.click(screen.getByTestId("save-template-button"));
    const dialog = screen.getByTestId("save-template");
    const save = within(dialog).getByRole("button", { name: "Save" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    fireEvent.change(within(dialog).getByLabelText("Template reference"), { target: { value: "docs-base:1" } });
    fireEvent.click(within(dialog).getByLabelText("Also save the workspace"));
    fireEvent.change(within(dialog).getByLabelText("Paths to leave out (optional)"), { target: { value: "/home/agent/.cache\n\n/tmp/x\n" } });
    fireEvent.click(save);
    await waitFor(() => expect(screen.getByTestId("save-done").textContent).toContain("docs-base:1"));
    expect(mockCalls("TemplateService.Save").map((c) => c.args)).toEqual([
      [{ sandbox: "sb-c4e512", ref: "docs-base:1", include_workspace: true, exclude: ["/home/agent/.cache", "/tmp/x"] }],
    ]);
    expect(mockCalls("SandboxService.Wait").length).toBe(1);
    expect(mockState().templates.some((t) => t.ref === "docs-base:1")).toBe(true);
  });

  it("stops a running sandbox for the save, and does not offer to save its direct workspace", async () => {
    renderTab("sb-7f3a9c");
    fireEvent.click(screen.getByTestId("save-template-button"));
    const dialog = screen.getByTestId("save-template");
    // The daemon refuses to save a running sandbox that it cannot stop.
    expect(within(dialog).getByTestId("save-stops").textContent).toContain("Sandpit stops it for the save, then starts it again.");
    expect(within(dialog).queryByLabelText("Also save the workspace")).toBeNull();
    fireEvent.change(within(dialog).getByLabelText("Template reference"), { target: { value: "a:1" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Stop and save" }));
    await waitFor(() => expect(mockCalls("TemplateService.Save").map((c) => c.args)).toEqual([[{ sandbox: "sb-7f3a9c", ref: "a:1", stop: true }]]));
  });

  it("shows the kits of a sandbox, with the phase and the kept data", async () => {
    renderTab();
    const section = screen.getByTestId("kits-section");
    await waitFor(() => expect(within(section).getByTestId("sandbox-kit-surface")).toBeTruthy());
    expect(mockCalls("KitService.SandboxKit").map((c) => c.args)).toEqual([["sb-7f3a9c"]]);
    expect(Array.from(within(section).getByTestId("sandbox-kit-refs").querySelectorAll("li"), (li) => li.textContent)).toEqual([
      "ghcr.io/acme/kits/node-tools:1.4 (workload kit)",
      "ghcr.io/acme/kits/docker:2",
    ]);
    expect(within(section).getByTestId("sandbox-kit-phase").textContent).toBe("Kits ready");
    expect(within(section).getByTestId("sandbox-kit-kept").querySelector("li")?.textContent).toBe(
      "Kept volume: /home/agent/.npm (volume 0123456789abcdef, 380 MiB)",
    );
    expect(within(section).getByTestId("sandbox-kit-surface").textContent).toContain("privileged: true");
    expect(within(section).getByRole("link", { name: "Kits" }).getAttribute("href")).toBe("#/kits");
  });

  it("shows no kits for a sandbox with no kits", () => {
    renderTab("sb-2b81d0");
    expect(screen.queryByTestId("kits-section")).toBeNull();
    expect(mockCalls("KitService.SandboxKit")).toHaveLength(0);
  });

  it("shows the kit summary when the kit state cannot load", async () => {
    mockState().daemonUp = false;
    renderTab();
    const section = screen.getByTestId("kits-section");
    await waitFor(() => expect(within(section).getByTestId("error-note").dataset.code).toBe("unavailable"));
    expect(within(section).getByTestId("sandbox-kit-phase").textContent).toBe("Kits ready");
    expect(within(section).queryByTestId("sandbox-kit-kept")).toBeNull();
  });

  it("shows the texts of the xss scenario as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const { container } = renderTab("sb-7f3a9c");
    await waitFor(() => expect(screen.getAllByTestId("port-row").length).toBe(1));
    expect(screen.getByTestId("sandbox-details").textContent).toContain(probes.img);
    await waitFor(() => expect(screen.getByTestId("sandbox-kit-kept").textContent).toContain(probes.iframe.slice(0, 20)));
    expect(screen.getByTestId("sandbox-kit-refs").textContent).toContain(probes.img.slice(0, 20));
    expect(container.querySelector("img, iframe, script, svg")).toBeNull();
    expect(window.__xss).toBeUndefined();
  });
});

describe("parseExcludes", () => {
  it("takes absolute paths, one on each line", () => {
    expect(parseExcludes(" /a \n\n/b/c\n")).toEqual({ paths: ["/a", "/b/c"], error: "" });
    expect(parseExcludes("")).toEqual({ paths: [], error: "" });
  });

  it("takes paths in the home folder of the agent", () => {
    expect(parseExcludes("~/.cache\n/var/tmp")).toEqual({ paths: ["~/.cache", "/var/tmp"], error: "" });
  });

  it("refuses relative paths, unsafe characters and too many paths", () => {
    expect(parseExcludes("relative/path").error).not.toBe("");
    for (const bad of ["/", "~/", "~", "~user/x", "/a/../b", "/a//b", "/a/", "~/./x", "~/.."]) {
      expect(parseExcludes(bad).error, bad).not.toBe("");
    }
    expect(parseExcludes("/a\u202Eb").error).not.toBe("");
    expect(parseExcludes(Array.from({ length: MaxExcludes + 1 }, (_, i) => `/p${i}`).join("\n")).error).not.toBe("");
  });
});

describe("MCP servers of the Settings tab", () => {
  function mcpRow(name: string): HTMLElement {
    const el = screen.getAllByTestId("sandbox-mcp-row").find((r) => r.dataset.name === name);
    if (!el) {
      throw new Error(`no row ${name}`);
    }
    return el;
  }

  it("shows the last result of a server that does not run", async () => {
    for (const m of mockState().mcpServers) {
      m.approved = true;
    }
    renderTab();
    expect((await screen.findByTestId("sandbox-mcp-last")).textContent).toBe("Last result: Ready, 4 tools, 42 min ago");
    expect(within(mcpRow("files")).getByText("Stopped")).toBeTruthy();
  });

  it("shows the state of each server in the sandbox", async () => {
    renderTab();
    await waitFor(() => expect(screen.getAllByTestId("sandbox-mcp-row").length).toBe(4));
    expect(mockCalls("McpService.Sandbox").map((c) => c.args)).toEqual([["sb-7f3a9c", false]]);
    expect(screen.getAllByTestId("sandbox-mcp-row").map((r) => `${r.dataset.name}:${r.dataset.state}`)).toEqual([
      "files:needs_approval",
      "github:ready",
      "linear:needs_login",
      "sentry:failed",
    ]);
    expect(screen.getByTestId("mcp-gateway-url").textContent).toBe("http://mcp.sandpit.internal:8811/mcp");
    expect(mcpRow("github").textContent).toContain("Ready");
    expect(mcpRow("github").textContent).toContain("All sandboxes");
    expect(mcpRow("files").textContent).toContain("This sandbox");
    expect(mcpRow("files").textContent).toContain("claude-sandpit-mcp-files");
    expect(within(mcpRow("sentry")).getByTestId("sandbox-mcp-error").textContent).toBe("the server answered with the status 502 Bad Gateway");
    const signIn = within(mcpRow("linear")).getByRole("link", { name: "Sign in" });
    expect(signIn.getAttribute("href")).toBe("#/mcp");
    expect(within(mcpRow("files")).getByRole("link", { name: "Check and approve" }).getAttribute("href")).toBe("#/mcp");
    expect(screen.queryByTestId("mcp-no-gateway")).toBeNull();
  });

  it("turns a global server off for this sandbox and on again", async () => {
    renderTab();
    await waitFor(() => expect(screen.getAllByTestId("sandbox-mcp-row").length).toBe(4));
    fireEvent.click(screen.getByRole("button", { name: "Turn off github for this sandbox" }));
    await waitFor(() => expect(mcpRow("github").dataset.state).toBe("disabled"));
    expect(mockCalls("McpService.SetEnabled").map((c) => c.args)).toEqual([["claude-sandpit", "github", false]]);
    expect(screen.getByTestId("mcp-section-note").textContent).toContain("Sandpit added a copy of the global definition");
    expect(mcpRow("github").textContent).toContain("This sandbox");
    fireEvent.click(screen.getByRole("button", { name: "Turn on github for this sandbox" }));
    await waitFor(() => expect(mcpRow("github").dataset.state).toBe("ready"));
    expect(mockCalls("McpService.SetEnabled").at(-1)?.args).toEqual(["claude-sandpit", "github", true]);
    expect(screen.getByTestId("mcp-section-note").textContent).toContain("uses the global definition of the MCP server github again");
  });

  it("lists the tools, with the descriptions as text", async () => {
    renderTab();
    await waitFor(() => expect(screen.getAllByTestId("sandbox-mcp-row").length).toBe(4));
    fireEvent.click(screen.getByTestId("mcp-show-tools"));
    await waitFor(() => expect(screen.getAllByTestId("sandbox-mcp-tool").length).toBe(3));
    expect(mockCalls("McpService.Sandbox").at(-1)?.args).toEqual(["sb-7f3a9c", true]);
    const tools = screen.getAllByTestId("sandbox-mcp-tool");
    expect(tools.map((t) => t.dataset.name)).toEqual(["search_code", "create_issue", "delete_repository"]);
    expect(within(tools[1]).getByTestId("sandbox-mcp-tool-description").textContent).toBe("Open a new issue in a repository.\nGive the title and the body.");
    expect(tools[2].textContent).toContain("Blocked");
    expect(tools[0].textContent).toContain("Allowed");
  });

  it("tells that the sandbox has no gateway", async () => {
    mockState().info.mcp = { gateway: false, servers: 5 };
    renderTab();
    expect((await screen.findByTestId("mcp-no-gateway")).textContent).toContain("This sandbox has no MCP gateway.");
    expect(screen.queryByTestId("mcp-show-tools")).toBeNull();
  });

  it("does not list the tools of a sandbox that does not run", async () => {
    renderTab("sb-c4e512");
    await waitFor(() => expect(screen.getAllByTestId("sandbox-mcp-row").length).toBe(3));
    expect(mcpRow("github").dataset.state).toBe("stopped");
    expect((screen.getByTestId("mcp-show-tools") as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByTestId("mcp-section").textContent).toContain("Start the sandbox to list the tools.");
  });

  it("shows the errors and the tools of the xss scenario as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const { container } = renderTab("sb-7f3a9c");
    await waitFor(() => expect(screen.getAllByTestId("sandbox-mcp-row").length).toBe(3));
    expect(within(mcpRow("github")).getByTestId("sandbox-mcp-error").textContent).toContain(probes.iframe.slice(0, 20));
    fireEvent.click(screen.getByTestId("mcp-show-tools"));
    await waitFor(() => expect(screen.getAllByTestId("sandbox-mcp-tool").length).toBe(2));
    const desc = screen.getAllByTestId("sandbox-mcp-tool-description")[0].textContent ?? "";
    expect(desc).toContain(probes.iframe.slice(0, 20));
    expect(desc).not.toMatch(/[\u202a-\u202e\u2066-\u2069\u200b]/);
    expect(container.querySelector("img, iframe, script, svg, object, embed")).toBeNull();
    expect(window.__xss).toBeUndefined();
  });
});

// The MCP servers tab of the Secrets screen against the mock services:
// each action calls the right binding, a login answer is gone from the
// state of the page after the submit, and the texts of a definition show
// only as text.

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { mockCalls, mockState, resetMock } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import SecretsScreen from "./index.tsx";
import { pageHas, reactStateHas } from "./testutil.ts";

function renderTab() {
  return render(<SecretsScreen params={{ tab: "mcp" }} path="/secrets/mcp" />);
}

async function loaded(n = 5): Promise<HTMLElement[]> {
  await waitFor(() => expect(screen.getAllByTestId("mcp-row").length).toBe(n));
  return screen.getAllByTestId("mcp-row");
}

function row(name: string, scope = "global"): HTMLElement {
  const el = screen.getAllByTestId("mcp-row").find((r) => r.dataset.name === name && r.dataset.scope === scope);
  if (!el) {
    throw new Error(`no row ${scope}/${name}`);
  }
  return el;
}

describe("MCP servers tab", () => {
  it("lists the definitions, the global scope first, with their state", async () => {
    renderTab();
    const rows = await loaded();
    expect(rows.map((r) => `${r.dataset.scope}/${r.dataset.name}`)).toEqual([
      "global/github",
      "global/linear",
      "global/sentry",
      "claude-sandpit/files",
      "codex-webapp/github",
    ]);
    expect(screen.getByText("5 MCP servers, 1 waits for approval")).toBeTruthy();
    expect(screen.getByTestId("tab-mcp").getAttribute("aria-current")).toBe("page");
    expect(mockCalls("McpService.List").map((c) => c.args)).toEqual([[""]]);
    expect(within(row("github")).getByTestId("mcp-state").textContent).toBe("On");
    expect(row("github").textContent).toContain("Secret github (bearer token)");
    expect(within(row("linear")).getByTestId("mcp-state").textContent).toBe("OnSign-in needed");
    expect(within(row("linear")).getByRole("button", { name: "Sign in to linear" })).toBeTruthy();
    expect(within(row("files", "claude-sandpit")).getByTestId("mcp-state").textContent).toBe("Waits for approval");
    expect(row("files", "claude-sandpit").textContent).toContain("(environment file)");
    expect(row("files", "claude-sandpit").textContent).toContain("npx -y @modelcontextprotocol/server-filesystem /workspace");
    const turn = within(row("files", "claude-sandpit")).getByRole("button", { name: "Turn off files" }) as HTMLButtonElement;
    expect(turn.disabled).toBe(true);
    expect(within(row("github", "codex-webapp")).getByTestId("mcp-state").textContent).toBe("Off");
    expect(screen.queryByTestId("mcp-gateway-off")).toBeNull();
  });

  it("adds a remote server with an OAuth login", async () => {
    renderTab();
    await loaded();
    fireEvent.click(screen.getByTestId("mcp-add"));
    const dialog = screen.getByTestId("mcp-add-dialog");
    fireEvent.change(within(dialog).getByTestId("mcp-add-name"), { target: { value: "notion" } });
    fireEvent.change(within(dialog).getByTestId("mcp-add-url"), { target: { value: "http://mcp.notion.com/mcp" } });
    expect(within(dialog).getByRole("alert").textContent).toBe("The address must start with https://.");
    expect((within(dialog).getByRole("button", { name: "Add" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(within(dialog).getByTestId("mcp-add-url"), { target: { value: " https://mcp.notion.com/mcp " } });
    fireEvent.change(within(dialog).getByTestId("mcp-add-auth"), { target: { value: "oauth" } });
    fireEvent.change(within(dialog).getByLabelText("OAuth scopes"), { target: { value: "read, write" } });
    fireEvent.change(within(dialog).getByTestId("mcp-add-scope"), { target: { value: "claude-sandpit" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Add" }));
    await waitFor(() => expect(screen.queryByTestId("mcp-add-dialog")).toBeNull());
    expect(mockCalls("McpService.AddRemote").map((c) => c.args)).toEqual([
      [
        {
          name: "notion",
          scope: "claude-sandpit",
          transport: "http",
          url: "https://mcp.notion.com/mcp",
          auth: "oauth",
          secret: "",
          kind: "",
          header: "",
          client_id: "",
          scopes: ["read", "write"],
        },
      ],
    ]);
    expect(screen.getByTestId("mcp-note").textContent).toContain("Added the MCP server notion. Select Sign in to log in to it.");
    await loaded(6);
    expect(within(row("notion", "claude-sandpit")).getByTestId("mcp-state").textContent).toBe("OnSign-in needed");
  });

  it("adds a remote server with a secret in a header, and shows the error of the daemon", async () => {
    renderTab();
    await loaded();
    fireEvent.click(screen.getByTestId("mcp-add"));
    const dialog = screen.getByTestId("mcp-add-dialog");
    fireEvent.change(within(dialog).getByTestId("mcp-add-name"), { target: { value: "github" } });
    fireEvent.change(within(dialog).getByTestId("mcp-add-url"), { target: { value: "https://api.example.com/mcp" } });
    fireEvent.change(within(dialog).getByTestId("mcp-add-auth"), { target: { value: "secret" } });
    fireEvent.change(within(dialog).getByTestId("mcp-add-secret"), { target: { value: "example" } });
    fireEvent.change(within(dialog).getByLabelText("Sent as"), { target: { value: "header" } });
    expect(within(dialog).getByRole("alert").textContent).toBe("Type the name of the header that gets the secret.");
    fireEvent.change(within(dialog).getByLabelText("Header"), { target: { value: "X-Api-Key" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Add" }));
    const note = await within(dialog).findByTestId("error-note");
    expect(note.dataset.code).toBe("conflict");
    expect(mockCalls("McpService.AddRemote")[0].args[0]).toMatchObject({ auth: "secret", secret: "example", kind: "header", header: "X-Api-Key" });
  });

  it("shows the definition of an environment file and approves it", async () => {
    renderTab();
    await loaded();
    fireEvent.click(within(row("files", "claude-sandpit")).getByRole("button", { name: "Check and approve files" }));
    const dialog = screen.getByTestId("mcp-definition");
    await within(dialog).findByTestId("mcp-definition-fields");
    expect(mockCalls("McpService.Get").map((c) => c.args)).toEqual([["claude-sandpit", "files"]]);
    expect(within(dialog).getByTestId("mcp-env-warning")).toBeTruthy();
    expect(within(dialog).getByTestId("mcp-def-command").textContent).toBe("npx-y@modelcontextprotocol/server-filesystem/workspace");
    expect(within(dialog).getByTestId("mcp-def-secrets").textContent).toBe("API_TOKEN=files-token");
    expect(within(dialog).getByTestId("mcp-def-hosts").textContent).toBe("registry.npmjs.org");
    fireEvent.click(within(dialog).getByTestId("mcp-approve"));
    await waitFor(() => expect(screen.queryByTestId("mcp-definition")).toBeNull());
    expect(mockCalls("McpService.Approve").map((c) => c.args)).toEqual([["claude-sandpit", "files"]]);
    expect(screen.getByTestId("mcp-note").textContent).toContain("Approved the MCP server files (claude-sandpit).");
    await waitFor(() => expect(row("files", "claude-sandpit").dataset.approved).toBe("true"));
  });

  it("turns a server off and on", async () => {
    renderTab();
    await loaded();
    fireEvent.click(within(row("sentry")).getByRole("button", { name: "Turn off sentry" }));
    await waitFor(() => expect(within(row("sentry")).getByTestId("mcp-state").textContent).toBe("Off"));
    expect(mockCalls("McpService.SetEnabled").map((c) => c.args)).toEqual([["global", "sentry", false]]);
    expect(screen.getByTestId("mcp-note").textContent).toContain("Turned off the MCP server sentry (All sandboxes).");
    fireEvent.click(within(row("github", "codex-webapp")).getByRole("button", { name: "Turn on github" }));
    // The copy of the global definition goes, and the sandbox uses the global definition again.
    await loaded(4);
    expect(mockCalls("McpService.SetEnabled").at(-1)?.args).toEqual(["codex-webapp", "github", true]);
    expect(screen.getByTestId("mcp-note").textContent).toContain("uses the global definition of the MCP server github again");
  });

  it("signs in with the browser through AppService.OpenURL", async () => {
    renderTab();
    await loaded();
    fireEvent.click(within(row("linear")).getByRole("button", { name: "Sign in to linear" }));
    const dialog = screen.getByTestId("mcp-login-dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Sign in" }));
    await within(dialog).findByTestId("mcp-login-running");
    expect(mockCalls("McpService.Login").map((c) => c.args)).toEqual([["global", "linear", "browser"]]);
    await waitFor(() => expect(mockCalls("AppService.OpenURL").length).toBe(1));
    const url = mockCalls("AppService.OpenURL")[0].args[0] as string;
    expect(url).toMatch(/^https:\/\/auth\.example\.com\/oauth\/authorize\?/);
    expect(within(dialog).getByTestId("mcp-login-url").textContent).toBe(url);
    // The mock ends a browser login after 1.5 s.
    await within(dialog).findByTestId("mcp-login-done", {}, { timeout: 5000 });
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(within(row("linear")).getByTestId("mcp-state").textContent).toBe("OnSigned in"));
    expect(mockCalls("McpService.CancelLogin")).toEqual([]);
    expect(within(row("linear")).getByRole("button", { name: "Sign out of linear" })).toBeTruthy();
  });

  it("signs in with the address from the browser and keeps no answer in the state", async () => {
    const { container } = renderTab();
    await loaded();
    fireEvent.click(within(row("linear")).getByRole("button", { name: "Sign in to linear" }));
    const dialog = screen.getByTestId("mcp-login-dialog");
    fireEvent.click(within(dialog).getByLabelText("Copy the address from the browser", { exact: false }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Sign in" }));
    const running = await within(dialog).findByTestId("mcp-login-running");
    expect(running.dataset.method).toBe("manual");
    expect(mockCalls("McpService.Login").map((c) => c.args)).toEqual([["global", "linear", "manual"]]);
    const answer = "http://127.0.0.1:43123/callback?code=NeverKeptCode5150&state=mock";
    const field = within(dialog).getByTestId("mcp-login-code") as HTMLInputElement;
    expect(field.type).toBe("password");
    fireEvent.input(field, { target: { value: answer } });
    expect(reactStateHas(container, "NeverKeptCode5150")).toBe(false);
    fireEvent.click(within(dialog).getByRole("button", { name: "Send" }));
    expect(field.value).toBe("");
    await within(dialog).findByTestId("mcp-login-done");
    const opID = mockState().operations.at(-1)?.id;
    expect(mockCalls("McpService.SubmitLoginCode").map((c) => c.args)).toEqual([[opID, answer]]);
    expect(reactStateHas(container, "NeverKeptCode5150")).toBe(false);
    expect(pageHas("NeverKeptCode5150")).toBe(false);
  });

  it("cancels a running sign-in when the dialog closes", async () => {
    renderTab();
    await loaded();
    fireEvent.click(within(row("linear")).getByRole("button", { name: "Sign in to linear" }));
    const dialog = screen.getByTestId("mcp-login-dialog");
    fireEvent.click(within(dialog).getByLabelText("Copy the address from the browser", { exact: false }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Sign in" }));
    await within(dialog).findByTestId("mcp-login-running");
    const opID = mockState().operations.at(-1)?.id;
    fireEvent.click(within(dialog).getByTestId("mcp-login-cancel"));
    expect(screen.queryByTestId("mcp-login-dialog")).toBeNull();
    await waitFor(() => expect(mockCalls("McpService.CancelLogin").map((c) => c.args)).toEqual([[opID]]));
  });

  it("signs out and removes a server after the user agrees", async () => {
    mockState().mcpServers[1].auth_state = "oauth";
    renderTab();
    await loaded();
    fireEvent.click(within(row("linear")).getByRole("button", { name: "Sign out of linear" }));
    fireEvent.click(screen.getByRole("button", { name: "Sign out" }));
    await waitFor(() => expect(mockCalls("McpService.Logout").map((c) => c.args)).toEqual([["global", "linear"]]));
    await waitFor(() => expect(within(row("linear")).getByTestId("mcp-state").textContent).toBe("OnSign-in needed"));
    fireEvent.click(within(row("sentry")).getByRole("button", { name: "Remove sentry" }));
    fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    await loaded(4);
    expect(mockCalls("McpService.Remove").map((c) => c.args)).toEqual([["global", "sentry"]]);
    expect(screen.getByTestId("mcp-note").textContent).toContain("Removed the MCP server sentry (All sandboxes).");
  });

  it("offers a sign-in and a sign-out when the tokens do not work any more", async () => {
    mockState().mcpServers[1].auth_state = "login_expired";
    renderTab();
    await loaded();
    expect(within(row("linear")).getByTestId("mcp-state").textContent).toBe("OnSign in again");
    expect(within(row("linear")).getByRole("button", { name: "Sign in to linear" })).toBeTruthy();
    fireEvent.click(within(row("linear")).getByRole("button", { name: "Sign out of linear" }));
    fireEvent.click(screen.getByRole("button", { name: "Sign out" }));
    await waitFor(() => expect(mockCalls("McpService.Logout").map((c) => c.args)).toEqual([["global", "linear"]]));
  });

  it("tells that the gateway is off", async () => {
    mockState().info.mcp = { gateway: false, servers: 5 };
    renderTab();
    await loaded();
    expect((await screen.findByTestId("mcp-gateway-off")).textContent).toContain("The MCP gateway is off.");
  });

  it("shows an empty list", async () => {
    resetMock("empty", { opDelay: 0 });
    renderTab();
    expect((await screen.findByTestId("mcp-empty")).textContent).toContain("You have no MCP servers.");
  });

  it("shows hostile texts as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const { container } = renderTab();
    await loaded();
    expect(container.querySelector("img, iframe, script, svg, object, embed, a[href^='javascript']")).toBeNull();
    expect(container.textContent).toContain(probes.link.slice(0, 20));
    expect(container.textContent).not.toMatch(/[\u202a-\u202e\u2066-\u2069\u200b]/);
    fireEvent.click(within(screen.getAllByTestId("mcp-row")[0]).getByRole("button", { name: /^Show the definition of / }));
    const dialog = screen.getByTestId("mcp-definition");
    await within(dialog).findByTestId("mcp-definition-fields");
    expect(dialog.querySelector("img, iframe, script, svg, object, embed")).toBeNull();
    expect(dialog.textContent).not.toMatch(/[\u202a-\u202e\u2066-\u2069\u200b]/);
    expect((window as unknown as { __xss?: number }).__xss).toBeUndefined();
  });

  it("keeps the Secrets tab on /secrets", async () => {
    render(<SecretsScreen params={{}} path="/secrets" />);
    await waitFor(() => expect(screen.getAllByTestId("service-row").length).toBe(3));
    expect(screen.getByTestId("tab-secrets").getAttribute("aria-current")).toBe("page");
    expect(screen.queryByTestId("mcp-table")).toBeNull();
  });
});

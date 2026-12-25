// The Network tab against the mock services.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { startEvents } from "../../lib/events.ts";
import type { api } from "../../lib/services.ts";
import { mockCalls, mockState, resetMock, sendEvents } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import { cleanText } from "../../lib/text.ts";
import { NetworkTab } from "./NetworkTab.tsx";

function sandbox(id: string): api.Sandbox {
  const sb = mockState().sandboxes.find((s) => s.id === id);
  if (!sb) {
    throw new Error(`no sandbox ${id}`);
  }
  return JSON.parse(JSON.stringify(sb)) as api.Sandbox;
}

async function rows(n: number): Promise<HTMLElement[]> {
  await waitFor(() => expect(screen.queryAllByTestId("network-row").length).toBe(n));
  return screen.getAllByTestId("network-row");
}

describe("Network tab", () => {
  it("loads the last 200 records of the sandbox, the newest first", async () => {
    render(<NetworkTab sandbox={sandbox("sb-7f3a9c")} />);
    const list = await rows(4);
    expect(mockCalls("NetworkService.Log").map((c) => c.args)).toEqual([[{ sandbox: "sb-7f3a9c", limit: 200 }]]);
    expect(list[0].textContent).toContain("api.anthropic.com:443");
    expect(list[1].textContent).toContain("github.com:443");
    expect(list[0].dataset.decision).toBe("allow");
    expect(list[2].dataset.kind).toBe("mcp");
  });

  it("shows the server and the tool of an MCP call, with no rule button", async () => {
    render(<NetworkTab sandbox={sandbox("sb-7f3a9c")} />);
    const list = await rows(4);
    const mcp = list.filter((r) => r.dataset.kind === "mcp");
    expect(mcp.length).toBe(2);
    expect(within(mcp[0]).getByTestId("network-mcp").textContent).toBe("MCP global/github tool delete_repository");
    expect(mcp[0].textContent).toContain("tools/call delete_repository");
    expect(mcp[0].textContent).toContain("the definition of the MCP server blocks the tool");
    expect(mcp[0].textContent).not.toContain("api.githubcopilot.com");
    for (const r of mcp) {
      expect(within(r).queryByRole("button")).toBeNull();
      expect(within(r).getByText("No rule").title).toContain("A network rule does not change an MCP call");
    }
    fireEvent.change(screen.getByTestId("network-filter"), { target: { value: "mcp" } });
    expect(screen.getAllByTestId("network-row").map((r) => r.dataset.kind)).toEqual(["mcp", "mcp"]);
  });

  it("reads the MCP fields of a live decision", async () => {
    startEvents();
    render(<NetworkTab sandbox={sandbox("sb-7f3a9c")} />);
    await rows(4);
    act(() => {
      sendEvents([
        {
          type: "network.decision",
          sandbox: "claude-sandpit",
          data: {
            host: "stdio:mcp-files",
            port: 0,
            decision: "allow",
            time: new Date().toISOString(),
            path_type: "mcp",
            kind: "mcp-call",
            rule_id: "mcp:claude-sandpit/files",
            mcp_server: "claude-sandpit/files",
            mcp_method: "tools/call",
            mcp_tool: "read_file",
          },
        },
      ]);
    });
    const list = await rows(5);
    expect(list[0].dataset.kind).toBe("mcp");
    expect(within(list[0]).getByTestId("network-mcp").textContent).toBe("MCP claude-sandpit/files tool read_file");
  });

  it("keeps the rule button on a connection of the MCP gateway", async () => {
    startEvents();
    render(<NetworkTab sandbox={sandbox("sb-7f3a9c")} />);
    await rows(4);
    act(() => {
      sendEvents([
        {
          type: "network.decision",
          sandbox: "claude-sandpit",
          data: {
            host: "mcp.linear.app",
            ip: "203.0.113.9",
            port: 443,
            decision: "allow",
            time: new Date().toISOString(),
            path_type: "mcp",
            kind: "network",
            rule_id: "mcp:global/linear",
          },
        },
      ]);
    });
    const list = await rows(5);
    expect(list[0].dataset.kind).toBe("mcp");
    expect(within(list[0]).queryByTestId("network-mcp")).toBeNull();
    expect(list[0].textContent).toContain("MCP");
    expect(list[0].textContent).toContain("mcp.linear.app:443");
    fireEvent.click(within(list[0]).getByRole("button", { name: "Deny mcp.linear.app:443" }));
    await waitFor(() => expect(screen.getByTestId("rule-made")).toBeTruthy());
    expect(mockCalls("NetworkService.RuleForRecord").map((c) => c.args)).toEqual([
      [{ sandbox: "sb-7f3a9c", host: "mcp.linear.app", ip: "203.0.113.9", port: 443, path_type: "mcp", kind: "network", decision: "deny", scope: "sandbox" }],
    ]);
    fireEvent.change(screen.getByTestId("network-filter"), { target: { value: "mcp" } });
    expect(screen.getAllByTestId("network-row").map((r) => r.dataset.kind)).toEqual(["mcp", "mcp", "mcp"]);
  });

  it("makes a rule for the exact host and port of a row", async () => {
    render(<NetworkTab sandbox={sandbox("sb-7f3a9c")} />);
    await rows(4);
    fireEvent.click(screen.getByRole("button", { name: "Deny github.com:443" }));
    await waitFor(() => expect(screen.getByTestId("rule-made")).toBeTruthy());
    expect(mockCalls("NetworkService.RuleForRecord").map((c) => c.args)).toEqual([
      [{ sandbox: "sb-7f3a9c", host: "github.com", ip: "", port: 443, path_type: "transparent", kind: "", decision: "deny", scope: "sandbox" }],
    ]);
    expect(screen.getByTestId("rule-made").textContent).toContain("denies github.com:443 for this sandbox");
    const rule = mockState().rules.at(-1);
    expect(rule?.hosts).toEqual(["github.com:443"]);
  });

  it("has only the button that changes something, and tells what a rule does now", async () => {
    render(<NetworkTab sandbox={sandbox("sb-2b81d0")} />);
    const [telemetry, address] = await rows(2);
    // A rule of the user denies the first host. A deny rule always wins.
    await waitFor(() => expect(telemetry.textContent).toContain("Denied by a rule"));
    expect(within(telemetry).queryByRole("button")).toBeNull();
    expect(within(address).getAllByRole("button").map((b) => b.textContent)).toEqual(["Allow"]);
    fireEvent.click(within(address).getByRole("button", { name: "Allow 203.0.113.7:22" }));
    await waitFor(() => expect(within(address).getByTestId("network-now").textContent).toBe("Allowed now"));
    // The record keeps the decision of its time.
    expect(address.dataset.decision).toBe("deny");
    expect(within(address).getAllByRole("button").map((b) => b.textContent)).toEqual(["Deny"]);
    fireEvent.click(within(address).getByRole("button", { name: "Deny 203.0.113.7:22" }));
    await waitFor(() => expect(address.textContent).toContain("Denied by a rule"));
    expect(within(address).queryByTestId("network-now")).toBeNull();
  });

  // An allow rule for one host has no effect beside this rule, so a button
  // that adds one would do nothing.
  it("tells that the rule of Block all hosts wins", async () => {
    mockState().rules.push({ id: "rule-all", kind: "network", source: "user", decision: "deny", hosts: ["**"], sandbox: "sb-7f3a9c" } as unknown as api.PolicyRule);
    mockState().policy.approvals.enabled = false;
    render(<NetworkTab sandbox={sandbox("sb-7f3a9c")} />);
    await rows(4);
    const row = screen.getAllByTestId("network-row").find((r) => r.querySelector(".host")?.textContent === "github.com:443")!;
    await waitFor(() => expect(row.textContent).toContain("Denied by a rule"));
    expect(within(row).getByTestId("network-now").textContent).toBe("Denied now");
    expect(within(row).queryByRole("button")).toBeNull();
    expect(screen.queryByTestId("approvals-offer")).toBeNull();
  });

  it("has no rule button on a lookup of a name", async () => {
    mockState().records.unshift({
      time: new Date().toISOString(),
      sandbox: "sb-2b81d0",
      host: "example.com",
      port: 53,
      decision: "deny",
      path_type: "dns",
      rule_id: "builtin:default",
    } as unknown as api.NetworkRecord);
    render(<NetworkTab sandbox={sandbox("sb-2b81d0")} />);
    const [lookup] = await rows(3);
    expect(within(lookup).queryByRole("button")).toBeNull();
    expect(within(lookup).getByText("No rule").title).toContain("Make the rule from the row of the connection");
  });

  it("offers to turn the approvals on when Sandpit denied an unknown host", async () => {
    mockState().policy.approvals.enabled = false;
    render(<NetworkTab sandbox={sandbox("sb-2b81d0")} />);
    const offer = await screen.findByTestId("approvals-offer");
    fireEvent.click(within(offer).getByRole("button", { name: "Turn on approvals" }));
    await waitFor(() => expect(screen.queryByTestId("approvals-offer")).toBeNull());
    expect(mockState().policy.approvals.enabled).toBe(true);
  });

  it("makes a rule for the address and port when the row has no host", async () => {
    render(<NetworkTab sandbox={sandbox("sb-2b81d0")} />);
    await rows(2);
    fireEvent.change(screen.getByTestId("rule-scope"), { target: { value: "global" } });
    fireEvent.click(screen.getByRole("button", { name: "Allow 203.0.113.7:22" }));
    await waitFor(() => expect(screen.getByTestId("rule-made")).toBeTruthy());
    expect(mockCalls("NetworkService.RuleForRecord").map((c) => c.args)).toEqual([
      [{ sandbox: "sb-2b81d0", host: "", ip: "203.0.113.7", port: 22, path_type: "tcp", kind: "", decision: "allow", scope: "global" }],
    ]);
    expect(screen.getByTestId("rule-made").textContent).toContain("for all sandboxes");
  });

  it("adds a live decision of the sandbox at the top, and skips the decisions of other sandboxes", async () => {
    startEvents();
    render(<NetworkTab sandbox={sandbox("sb-7f3a9c")} />);
    await rows(4);
    act(() => {
      sendEvents([
        { type: "network.decision", sandbox: "codex-webapp", data: { host: "other.example.com", port: 443, decision: "deny", time: new Date().toISOString() } },
        { type: "network.decision", sandbox: "claude-sandpit", data: { host: "pypi.org", port: 443, decision: "deny", time: new Date().toISOString(), rule_id: "builtin:default" } },
      ]);
    });
    const list = await rows(5);
    expect(list[0].textContent).toContain("pypi.org:443");
    expect(screen.queryByText(/other\.example\.com/)).toBeNull();
  });

  it("filters the rows by decision", async () => {
    render(<NetworkTab sandbox={sandbox("sb-7f3a9c")} />);
    await rows(4);
    fireEvent.change(screen.getByTestId("network-filter"), { target: { value: "deny" } });
    expect(screen.getAllByTestId("network-row").map((r) => r.dataset.kind)).toEqual(["mcp"]);
    fireEvent.change(screen.getByTestId("network-filter"), { target: { value: "allow" } });
    expect(screen.queryAllByTestId("network-row").length).toBe(3);
  });

  it("shows the error when the log does not load", async () => {
    mockState().daemonUp = false;
    render(<NetworkTab sandbox={sandbox("sb-7f3a9c")} />);
    await waitFor(() => expect(screen.getByTestId("error-note").dataset.code).toBe("unavailable"));
  });

  it("shows hosts, paths and reasons of the xss scenario as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const { container } = render(<NetworkTab sandbox={sandbox("sb-7f3a9c")} />);
    const list = await rows(5);
    expect(list[0].textContent).toContain(probes.iframe);
    const mcp = list.at(-1)!;
    expect(mcp.dataset.kind).toBe("mcp");
    expect(within(mcp).getByTestId("network-mcp").textContent).toContain(cleanText(probes.bidi));
    expect(within(mcp).getByTestId("network-mcp").textContent).toContain(cleanText(probes.img));
    expect(within(list[0]).getByRole("button", { name: /^(Allow|Deny) / })).toBeTruthy();
    expect(container.querySelector("img, iframe, script, svg")).toBeNull();
    expect((window as unknown as { __xss?: number }).__xss).toBeUndefined();
  });
});

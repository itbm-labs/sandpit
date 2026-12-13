// The Network tab against the mock services.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { startEvents } from "../../lib/events.ts";
import type { api } from "../../lib/services.ts";
import { mockCalls, mockState, resetMock, sendEvents } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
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
    const list = await rows(2);
    expect(mockCalls("NetworkService.Log").map((c) => c.args)).toEqual([[{ sandbox: "sb-7f3a9c", limit: 200 }]]);
    expect(list[0].textContent).toContain("api.anthropic.com:443");
    expect(list[1].textContent).toContain("github.com:443");
    expect(list[0].dataset.decision).toBe("allow");
  });

  it("makes a rule for the exact host and port of a row", async () => {
    render(<NetworkTab sandbox={sandbox("sb-7f3a9c")} />);
    await rows(2);
    fireEvent.click(screen.getByRole("button", { name: "Deny github.com:443" }));
    await waitFor(() => expect(screen.getByTestId("rule-made")).toBeTruthy());
    expect(mockCalls("NetworkService.RuleForRecord").map((c) => c.args)).toEqual([
      [{ sandbox: "sb-7f3a9c", host: "github.com", ip: "", port: 443, decision: "deny", scope: "sandbox" }],
    ]);
    expect(screen.getByTestId("rule-made").textContent).toContain("denies github.com for this sandbox");
    const rule = mockState().rules.at(-1);
    expect(rule?.hosts).toEqual(["github.com"]);
  });

  it("makes a rule for the address and port when the row has no host", async () => {
    render(<NetworkTab sandbox={sandbox("sb-2b81d0")} />);
    await rows(2);
    fireEvent.change(screen.getByTestId("rule-scope"), { target: { value: "global" } });
    fireEvent.click(screen.getByRole("button", { name: "Allow 203.0.113.7:22" }));
    await waitFor(() => expect(screen.getByTestId("rule-made")).toBeTruthy());
    expect(mockCalls("NetworkService.RuleForRecord").map((c) => c.args)).toEqual([
      [{ sandbox: "sb-2b81d0", host: "", ip: "203.0.113.7", port: 22, decision: "allow", scope: "global" }],
    ]);
    expect(screen.getByTestId("rule-made").textContent).toContain("for all sandboxes");
  });

  it("adds a live decision of the sandbox at the top, and skips the decisions of other sandboxes", async () => {
    startEvents();
    render(<NetworkTab sandbox={sandbox("sb-7f3a9c")} />);
    await rows(2);
    act(() => {
      sendEvents([
        { type: "network.decision", sandbox: "codex-webapp", data: { host: "other.example.com", port: 443, decision: "deny", time: new Date().toISOString() } },
        { type: "network.decision", sandbox: "claude-sandpit", data: { host: "pypi.org", port: 443, decision: "deny", time: new Date().toISOString(), rule_id: "builtin:default" } },
      ]);
    });
    const list = await rows(3);
    expect(list[0].textContent).toContain("pypi.org:443");
    expect(screen.queryByText(/other\.example\.com/)).toBeNull();
  });

  it("filters the rows by decision", async () => {
    render(<NetworkTab sandbox={sandbox("sb-7f3a9c")} />);
    await rows(2);
    fireEvent.change(screen.getByTestId("network-filter"), { target: { value: "deny" } });
    expect(screen.queryAllByTestId("network-row").length).toBe(0);
    expect(screen.getByTestId("network-empty")).toBeTruthy();
  });

  it("shows the error when the log does not load", async () => {
    mockState().daemonUp = false;
    render(<NetworkTab sandbox={sandbox("sb-7f3a9c")} />);
    await waitFor(() => expect(screen.getByTestId("error-note").dataset.code).toBe("unavailable"));
  });

  it("shows hosts, paths and reasons of the xss scenario as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const { container } = render(<NetworkTab sandbox={sandbox("sb-7f3a9c")} />);
    const list = await rows(2);
    expect(list[0].textContent).toContain(probes.iframe);
    expect(within(list[0]).getByRole("button", { name: /^Allow / })).toBeTruthy();
    expect(container.querySelector("img, iframe, script, svg")).toBeNull();
    expect((window as unknown as { __xss?: number }).__xss).toBeUndefined();
  });
});

// The Overview tab: the charts, the denied hosts and the ports.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { startEvents } from "../../lib/events.ts";
import type { api } from "../../lib/services.ts";
import { mockCalls, mockState, resetMock, sendEvents } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import { OverviewTab } from "./OverviewTab.tsx";

function sandbox(id: string): api.Sandbox {
  const sb = mockState().sandboxes.find((s) => s.id === id);
  if (!sb) {
    throw new Error(`no sandbox ${id}`);
  }
  return structuredClone(sb);
}

const tile = (name: string) => screen.getByTestId(`tile-${name}`);

describe("Overview tab", () => {
  it("shows the use of the last minutes with a line for each measure", async () => {
    render(<OverviewTab sandbox={sandbox("sb-7f3a9c")} />);
    await waitFor(() => expect(tile("cpu").textContent).toContain("23 %"));
    expect(screen.getByRole("heading", { name: /^Use/ }).textContent).toContain("in the last 20 min");
    expect(tile("memory").textContent).toContain("1.40 GiB");
    expect(tile("memory").textContent).toContain("of 8.00 GiB");
    expect(tile("disk").textContent).toContain("3.50 GiB");
    await waitFor(() => expect(tile("network").textContent).toContain("56.0 KiB sent, 3.44 MiB received"));
    expect(within(tile("cpu")).getByRole("img").getAttribute("aria-label")).toMatch(/^CPU in the last 20 min: now 23 %, lowest .* %, highest .* %$/);
    expect(tile("cpu").querySelector(".spark-stroke")?.getAttribute("d")).toMatch(/^M0 /);
    expect(tile("network").querySelectorAll(".spark-bar").length).toBe(2);
    // The app does not ask for the log of the time before the charts.
    const since = mockCalls("NetworkService.Log").map((c) => (c.args[0] as api.GetPolicyLogParams).since).filter(Boolean);
    expect(since.length).toBeGreaterThan(0);
  });

  it("shows the value at the pointer", async () => {
    render(<OverviewTab sandbox={sandbox("sb-7f3a9c")} />);
    await waitFor(() => expect(tile("cpu").textContent).toContain("23 %"));
    const chart = within(tile("cpu")).getByRole("img");
    chart.getBoundingClientRect = () => ({ left: 0, width: 200, right: 200, top: 0, bottom: 50, height: 50, x: 0, y: 0, toJSON: () => "" });
    fireEvent.pointerMove(chart, { clientX: 200 });
    expect(chart.querySelector(".spark-tip")?.textContent).toMatch(/^\d\d:\d\d:\d\d: 23 %$/);
    fireEvent.pointerLeave(chart);
    expect(chart.querySelector(".spark-tip")).toBeNull();
  });

  it("does not load the use of a sandbox that does not run", async () => {
    const sb = { ...sandbox("sb-7f3a9c"), state: "stopped" as api.SandboxState, disk_usage_bytes: 5 * 1024 ** 3 };
    render(<OverviewTab sandbox={sb} />);
    expect(screen.getByTestId("overview-stopped").textContent).toContain("Its disk has 5.00 GiB on this computer.");
    await waitFor(() => expect(mockCalls("NetworkService.Log").length).toBeGreaterThan(0));
    expect(mockCalls("SandboxService.Usage")).toEqual([]);
  });

  it("shows the tokens, the cost and the budget, and changes the budget", async () => {
    render(<OverviewTab sandbox={sandbox("sb-2b81d0")} />);
    const part = await screen.findByTestId("overview-tokens");
    await waitFor(() => expect(part.textContent).toMatch(/Estimated cost\$\d+\.\d\d in total, \$\d+\.\d\d today/));
    expect(within(part).getByRole("link", { name: "All numbers" }).getAttribute("href")).toBe("#/usage/sb-2b81d0");
    expect(part.textContent).toMatch(/Budget\$\d+\.\d\d of \$5\.00/);
    fireEvent.click(within(part).getByRole("button", { name: "Change the budget" }));
    fireEvent.click(screen.getByRole("button", { name: "No budget" }));
    await waitFor(() => expect(part.textContent).toContain("Set a budget"));
    expect(mockCalls("UsageService.SetBudget").map((c) => c.args)).toEqual([["sb-2b81d0", {}]]);
  });

  it("allows a denied host, and tells that a deny rule wins", async () => {
    render(<OverviewTab sandbox={sandbox("sb-2b81d0")} />);
    await waitFor(() => expect(screen.getAllByTestId("denied-row").length).toBe(2));
    const [telemetry, address] = screen.getAllByTestId("denied-row");
    expect(telemetry.textContent).toContain("telemetry.example.com:443");
    await waitFor(() => expect(telemetry.textContent).toContain("Denied by a rule"));
    expect(within(telemetry).queryByRole("button")).toBeNull();
    fireEvent.click(within(address).getByRole("button", { name: "Allow 203.0.113.7:22" }));
    await waitFor(() => expect(address.textContent).toContain("Allowed now"));
    expect(mockState().rules.at(-1)).toMatchObject({ decision: "allow", hosts: ["203.0.113.7:22"], sandbox: "sb-2b81d0" });
  });

  it("offers to turn the approvals on beside a denied host", async () => {
    mockState().policy.approvals.enabled = false;
    render(<OverviewTab sandbox={sandbox("sb-2b81d0")} />);
    const offer = await waitFor(() => screen.getByTestId("approvals-offer"));
    fireEvent.click(within(offer).getByRole("button", { name: "Turn on approvals" }));
    await waitFor(() => expect(screen.queryByTestId("approvals-offer")).toBeNull());
    expect(mockState().policy.approvals.enabled).toBe(true);
  });

  it("does not offer the approvals when the organisation turns them off, or with no denied host", async () => {
    mockState().policy.approvals.enabled = false;
    const view = render(<OverviewTab sandbox={sandbox("sb-7f3a9c")} />);
    await waitFor(() => expect(screen.getByTestId("denied-empty").textContent).toContain("denied no host"));
    await waitFor(() => expect(mockCalls("NetworkService.Policy").length).toBe(1));
    expect(screen.queryByTestId("approvals-offer")).toBeNull();
    view.unmount();
  });

  it("adds a new denied host at once", async () => {
    startEvents();
    render(<OverviewTab sandbox={sandbox("sb-7f3a9c")} />);
    await waitFor(() => expect(screen.getByTestId("denied-empty").textContent).toContain("denied no host"));
    const data = { host: "new.example.com", port: 443, decision: "deny", time: new Date().toISOString(), path_type: "transparent", rule_id: "builtin:default" };
    mockState().records.unshift({ ...data, sandbox: "sb-7f3a9c" } as unknown as api.NetworkRecord);
    act(() => sendEvents([{ type: "network.decision", sandbox: "claude-sandpit", data }]));
    await waitFor(() => expect(screen.getAllByTestId("denied-row").length).toBe(1));
  });

  it("opens a published port in the browser of the host", async () => {
    render(<OverviewTab sandbox={sandbox("sb-7f3a9c")} />);
    fireEvent.click(await waitFor(() => screen.getByRole("button", { name: "Open port 3000 in the browser" })));
    await waitFor(() => expect(mockState().opened).toEqual(["sb-7f3a9c 127.0.0.1:3000"]));
    // The page gives numbers, never a URL.
    expect(mockCalls("SandboxService.OpenPort")[0].args).toEqual(["sb-7f3a9c", "127.0.0.1", 3000]);
  });

  it("does not open a port that is not open", async () => {
    mockState().ports["sb-7f3a9c"][0].state = "stopped" as api.PortState;
    render(<OverviewTab sandbox={sandbox("sb-7f3a9c")} />);
    const open = await waitFor(() => screen.getByRole("button", { name: "Open port 3000 in the browser" }) as HTMLButtonElement);
    expect(open.disabled).toBe(true);
    expect(open.title).toContain("Start the sandbox first");
  });

  it("shows the texts of the xss scenario as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const sb = mockState().sandboxes[0];
    const { container } = render(<OverviewTab sandbox={structuredClone(sb)} />);
    mockState().records.unshift({ time: new Date().toISOString(), sandbox: sb.id, host: probes.iframe, port: 443, decision: "deny", path_type: "transparent", rule_id: "" } as unknown as api.NetworkRecord);
    await waitFor(() => expect(screen.getByTestId("overview-about")).toBeTruthy());
    await waitFor(() => expect(mockCalls("NetworkService.Log").length).toBeGreaterThan(0));
    expect(container.querySelector("img, iframe, script, svg:not([data-chart])")).toBeNull();
    expect((window as unknown as { __xss?: number }).__xss).toBeUndefined();
  });
});

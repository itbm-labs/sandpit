// The Network policy screen against the mock services.

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { startEvents } from "../../lib/events.ts";
import { mockCalls, mockState, resetMock, sendEvents } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import type { api } from "../../lib/services.ts";
import PolicyScreen from "./index.tsx";

function renderScreen() {
  return render(<PolicyScreen params={{}} path="/policy" />);
}

async function ruleRows(n: number): Promise<HTMLElement[]> {
  await waitFor(() => expect(screen.queryAllByTestId("global-rule").length).toBe(n));
  return screen.queryAllByTestId("global-rule");
}

describe("Network policy screen", () => {
  it("shows the preset in use and the policy file", async () => {
    renderScreen();
    await waitFor(() => expect(within(screen.getByTestId("preset-balanced")).getByText("In use")).toBeTruthy());
    expect(screen.getByTestId("screen-policy").textContent).toContain("/home/dev/.config/sandpit/policy.yaml");
    expect((screen.getByRole("radio", { name: /Balanced/ }) as HTMLInputElement).checked).toBe(true);
    expect((screen.getByTestId("preset-apply") as HTMLButtonElement).disabled).toBe(true);
  });

  it("changes the preset", async () => {
    renderScreen();
    await waitFor(() => expect(within(screen.getByTestId("preset-balanced")).getByText("In use")).toBeTruthy());
    fireEvent.click(screen.getByRole("radio", { name: /Deny all/ }));
    fireEvent.click(screen.getByTestId("preset-apply"));
    await waitFor(() => expect(within(screen.getByTestId("preset-deny-all")).getByText("In use")).toBeTruthy());
    expect(mockCalls("NetworkService.SetPreset").map((c) => c.args)).toEqual([["deny-all"]]);
    // The rules of the new preset load again.
    await waitFor(() => expect(mockCalls("NetworkService.Rules").length).toBe(2));
  });

  it("warns and asks before it allows all hosts", async () => {
    renderScreen();
    await waitFor(() => expect(within(screen.getByTestId("preset-balanced")).getByText("In use")).toBeTruthy());
    fireEvent.click(screen.getByRole("radio", { name: /Allow all/ }));
    expect(screen.getByTestId("allow-all-warning")).toBeTruthy();
    fireEvent.click(screen.getByTestId("preset-apply"));
    const dialog = screen.getByTestId("confirm-dialog");
    expect(mockCalls("NetworkService.SetPreset")).toEqual([]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Allow all" }));
    await waitFor(() => expect(mockCalls("NetworkService.SetPreset").map((c) => c.args)).toEqual([["allow-all"]]));
  });

  it("lists the global rules with their source, and the preset rules on request", async () => {
    renderScreen();
    const rows = await ruleRows(2);
    expect(rows.map((r) => r.dataset.source)).toEqual(["user", "user"]);
    expect(rows[0].textContent).toContain("registry.npmjs.org");
    expect(rows[0].textContent).toContain("GET · all paths");
    expect(screen.queryByText("pypi.org")).toBeNull();
    fireEvent.click(screen.getByTestId("show-preset"));
    const all = await ruleRows(4);
    const preset = all.filter((r) => r.dataset.source === "preset");
    expect(preset.length).toBe(2);
    expect(within(preset[0]).getByTestId("rule-source").textContent).toBe("Preset");
    expect((within(preset[0]).getByRole("button", { name: /^Remove the rule/ }) as HTMLButtonElement).disabled).toBe(true);
    expect(mockCalls("NetworkService.Rules").map((c) => c.args)).toEqual([
      ["", false],
      ["", true],
    ]);
  });

  it("removes a rule", async () => {
    renderScreen();
    await ruleRows(2);
    fireEvent.click(screen.getByRole("button", { name: "Remove the rule rule-4" }));
    await ruleRows(1);
    expect(mockCalls("NetworkService.RemoveRule").map((c) => c.args)).toEqual([["rule-4"]]);
  });

  it("adds a network rule for all sandboxes", async () => {
    renderScreen();
    await ruleRows(2);
    fireEvent.change(screen.getByLabelText("Hosts"), { target: { value: "api.example.com, example.org:8443" } });
    fireEvent.click(screen.getByTestId("rule-add"));
    await waitFor(() => expect(screen.getByTestId("rule-added")).toBeTruthy());
    expect(mockCalls("NetworkService.AddRule").map((c) => c.args)).toEqual([
      [{ decision: "allow", kind: "network", hosts: ["api.example.com", "example.org:8443"] }],
    ]);
    await ruleRows(3);
    expect((screen.getByLabelText("Hosts") as HTMLInputElement).value).toBe("");
  });

  it("adds an HTTP deny rule for one sandbox", async () => {
    renderScreen();
    await ruleRows(2);
    await waitFor(() => expect(within(screen.getByLabelText("Applies to")).getAllByRole("option").length).toBe(5));
    fireEvent.change(screen.getByLabelText("Decision"), { target: { value: "deny" } });
    fireEvent.change(screen.getByLabelText("Kind"), { target: { value: "http" } });
    fireEvent.change(screen.getByLabelText("Applies to"), { target: { value: "sb-7f3a9c" } });
    fireEvent.change(screen.getByLabelText("Hosts"), { target: { value: "api.github.com" } });
    fireEvent.click(screen.getByRole("checkbox", { name: "POST" }));
    fireEvent.change(screen.getByLabelText("Paths"), { target: { value: "/repos/*" } });
    fireEvent.click(screen.getByTestId("rule-add"));
    await waitFor(() => expect(mockCalls("NetworkService.AddRule").length).toBe(1));
    expect(mockCalls("NetworkService.AddRule")[0].args).toEqual([
      { decision: "deny", kind: "http", hosts: ["api.github.com"], sandbox: "sb-7f3a9c", methods: ["POST"], paths: ["/repos/*"] },
    ]);
  });

  it("warns about a pattern and checks the form before it sends", async () => {
    renderScreen();
    await ruleRows(2);
    fireEvent.click(screen.getByTestId("rule-add"));
    expect(screen.getByTestId("rule-problem").textContent).toBe("Give at least one host.");
    fireEvent.change(screen.getByLabelText("Hosts"), { target: { value: "*.example.com" } });
    expect(screen.getByTestId("wildcard-warning").textContent).toContain("*.example.com");
    fireEvent.change(screen.getByLabelText("Hosts"), { target: { value: "https://example.com/" } });
    fireEvent.click(screen.getByTestId("rule-add"));
    expect(screen.getByTestId("rule-problem")).toBeTruthy();
    expect(mockCalls("NetworkService.AddRule")).toEqual([]);
  });

  it("tests a URL against the policy", async () => {
    renderScreen();
    fireEvent.change(screen.getByLabelText("URL"), { target: { value: "https://registry.npmjs.org/react" } });
    fireEvent.click(screen.getByTestId("check-run"));
    const result = await screen.findByTestId("check-result");
    expect(result.dataset.decision).toBe("allow");
    expect(result.textContent).toContain("Allowed");
    expect(result.textContent).toContain("registry.npmjs.org:443");
    expect(result.textContent).toContain("rule-3");
    expect(result.textContent).toContain("The gateway decrypts the TLS traffic to this host.");
    expect(mockCalls("NetworkService.Check").map((c) => c.args)).toEqual([[{ url: "https://registry.npmjs.org/react" }]]);
  });

  it("does not send a URL that is not valid", async () => {
    renderScreen();
    fireEvent.change(screen.getByLabelText("URL"), { target: { value: "registry.npmjs.org" } });
    fireEvent.click(screen.getByTestId("check-run"));
    expect(screen.getByText(/Give the full URL/)).toBeTruthy();
    expect(mockCalls("NetworkService.Check")).toEqual([]);
  });

  it("shows the error when the daemon is down", async () => {
    mockState().daemonUp = false;
    renderScreen();
    await waitFor(() => expect(screen.getAllByTestId("error-note").length).toBeGreaterThan(0));
    expect(screen.getAllByTestId("error-note")[0].dataset.code).toBe("unavailable");
  });

  it("shows the hosts of the xss scenario as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const { container } = renderScreen();
    const rows = await ruleRows(2);
    expect(rows[1].textContent).toContain(probes.iframe);
    expect(rows[1].textContent).toContain("invoice-\uFFFDfdp.exe");
    expect(container.querySelector("img, iframe, script, svg")).toBeNull();
    expect((window as unknown as { __xss?: number }).__xss).toBeUndefined();
  });
});

describe("organisation policy", () => {
  it("shows no banner without an organisation policy", async () => {
    renderScreen();
    await ruleRows(2);
    await waitFor(() => expect(mockCalls("NetworkService.OrgPolicy").length).toBe(1));
    expect(screen.queryByTestId("org-banner")).toBeNull();
    expect(screen.queryAllByTestId("preset-block")).toEqual([]);
    expect(screen.queryAllByTestId("rule-locked")).toEqual([]);
  });

  it("shows the banner, the locked rules and the presets that the organisation does not allow", async () => {
    resetMock("org", { opDelay: 0 });
    renderScreen();
    const banner = await screen.findByTestId("org-banner");
    expect(banner.dataset.state).toBe("active");
    expect(banner.getAttribute("role")).toBe("note");
    expect(screen.getByTestId("org-name").textContent).toContain("acme-engineering");
    expect(screen.getByTestId("org-name").textContent).toContain("serial 7");
    expect(screen.getByTestId("org-mode").textContent).toContain("Closed");
    expect(screen.getByTestId("org-preset").textContent).toBe("At most Balanced.");
    expect(screen.getByTestId("org-approvals").textContent).toContain("Off.");
    expect(screen.getByTestId("org-rules").textContent).toBe("2 rules");
    // The policy ends in 5 days.
    expect(banner.className).toContain("warn");
    expect(screen.getByTestId("org-expiry-warning")).toBeTruthy();

    const rows = await ruleRows(4);
    const locked = rows.filter((r) => r.dataset.locked === "yes");
    expect(locked.map((r) => r.dataset.source)).toEqual(["org", "org"]);
    expect(within(locked[0]).getByTestId("rule-locked").getAttribute("title")).toBe("Your organisation locked the rule. You cannot change or remove it.");
    expect(within(locked[0]).getByTestId("rule-locked").querySelector(".lock-icon")).toBeTruthy();
    expect((within(locked[0]).getByRole("button", { name: /^Remove the rule/ }) as HTMLButtonElement).disabled).toBe(true);
    expect((within(rows[2]).getByRole("button", { name: /^Remove the rule/ }) as HTMLButtonElement).disabled).toBe(false);

    await waitFor(() => expect(within(screen.getByTestId("preset-balanced")).getByText("In use")).toBeTruthy());
    expect(screen.getByTestId("preset-allow-all").dataset.blocked).toBe("yes");
    expect(screen.getByTestId("preset-balanced").dataset.blocked).toBe("no");
    expect(screen.getByTestId("preset-deny-all").dataset.blocked).toBe("no");
    expect((screen.getByRole("radio", { name: /Allow all/ }) as HTMLInputElement).disabled).toBe(true);
    expect(within(screen.getByTestId("preset-allow-all")).getByTestId("preset-block").textContent).toBe(
      "Your organisation allows at most the preset Balanced.",
    );
    fireEvent.click(screen.getByRole("radio", { name: /Allow all/ }));
    expect(screen.queryByTestId("allow-all-warning")).toBeNull();
    expect(mockCalls("NetworkService.SetPreset")).toEqual([]);
  });

  it("tells that the organisation policy made a decision", async () => {
    resetMock("org", { opDelay: 0 });
    renderScreen();
    await screen.findByTestId("org-banner");
    fireEvent.change(screen.getByLabelText("URL"), { target: { value: "https://pastebin.com/raw/1" } });
    fireEvent.click(screen.getByTestId("check-run"));
    const result = await screen.findByTestId("check-result");
    expect(result.dataset.decision).toBe("deny");
    expect(screen.getByTestId("check-org").textContent).toContain("The organisation policy made this decision.");
  });

  it("shows the error of the daemon when the organisation refuses a preset", async () => {
    resetMock("org", { opDelay: 0 });
    renderScreen();
    await screen.findByTestId("org-banner");
    await waitFor(() => expect(within(screen.getByTestId("preset-balanced")).getByText("In use")).toBeTruthy());
    // The daemon got a new policy that the screen does not know yet.
    mockState().orgPolicy.preset = "balanced" as api.Preset;
    fireEvent.click(screen.getByRole("radio", { name: /Deny all/ }));
    fireEvent.click(screen.getByTestId("preset-apply"));
    await waitFor(() => expect(screen.getByTestId("error-note").dataset.code).toBe("forbidden"));
    expect(screen.getByTestId("error-note").textContent).toContain("the organisation policy sets the preset balanced");
    expect(mockState().policy.default).toBe("balanced");
  });

  it("warns that an expired policy blocks the network, and loads it again", async () => {
    resetMock("org", { opDelay: 0 });
    const st = mockState();
    st.orgPolicy = { ...st.orgPolicy, state: "expired" as never, error: "the policy bundle expired on 2026-01-01" };
    renderScreen();
    const banner = await screen.findByTestId("org-banner");
    expect(banner.dataset.state).toBe("expired");
    expect(banner.getAttribute("role")).toBe("alert");
    expect(banner.textContent).toContain("The organisation policy has expired");
    expect(banner.textContent).toContain("blocks the network of the running sandboxes");
    expect(screen.getByTestId("org-error").textContent).toBe("the policy bundle expired on 2026-01-01");
    expect(banner.textContent).toContain("/etc/sandpit/org");
    // The presets are not limited while the policy is not active.
    expect(screen.queryAllByTestId("preset-block")).toEqual([]);

    st.orgPolicy = { ...st.orgPolicy, state: "active" as never, error: undefined };
    fireEvent.click(screen.getByTestId("org-reload"));
    await waitFor(() => expect(screen.getByTestId("org-banner").dataset.state).toBe("active"));
    expect(mockCalls("NetworkService.ReloadOrgPolicy").length).toBe(1);
    await waitFor(() => expect(screen.getAllByTestId("preset-block").length).toBe(1));
  });

  it("shows the error when the daemon cannot load the bundle again", async () => {
    resetMock("org", { opDelay: 0 });
    renderScreen();
    await screen.findByTestId("org-banner");
    mockState().daemonUp = false;
    fireEvent.click(screen.getByTestId("org-reload"));
    await waitFor(() => expect(within(screen.getByTestId("org-banner")).getByTestId("error-note").dataset.code).toBe("unavailable"));
  });

  it("loads the organisation policy and the rules again on an event", async () => {
    startEvents();
    renderScreen();
    await ruleRows(2);
    expect(screen.queryByTestId("org-banner")).toBeNull();
    const org = resetMock("org", { opDelay: 0 }).orgPolicy;
    expect(org.state).toBe("active");
    sendEvents([{ type: "org.policy", data: { state: "active" } }]);
    await screen.findByTestId("org-banner");
    await ruleRows(4);
  });

  it("does not send a selected preset that a new organisation policy blocks", async () => {
    startEvents();
    renderScreen();
    await ruleRows(2);
    await waitFor(() => expect(within(screen.getByTestId("preset-balanced")).getByText("In use")).toBeTruthy());
    fireEvent.click(screen.getByRole("radio", { name: /Allow all/ }));
    expect((screen.getByTestId("preset-apply") as HTMLButtonElement).disabled).toBe(false);
    resetMock("org", { opDelay: 0 });
    sendEvents([{ type: "org.policy", data: { state: "active" } }]);
    await screen.findByTestId("org-banner");
    await waitFor(() => expect(screen.getByTestId("preset-allow-all").dataset.blocked).toBe("yes"));
    const apply = screen.getByTestId("preset-apply") as HTMLButtonElement;
    expect(apply.disabled).toBe(true);
    expect(apply.title).toBe("Your organisation allows at most the preset Balanced.");
    expect(mockCalls("NetworkService.SetPreset")).toEqual([]);
  });

  it("hides the banner for a daemon without organisation policies", async () => {
    resetMock("org", { opDelay: 0 });
    mockState().orgPolicy = { state: "none" as never, dir: "" };
    renderScreen();
    await ruleRows(4);
    expect(screen.queryByTestId("org-banner")).toBeNull();
  });

  it("shows the expired policy of the xss scenario as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const { container } = renderScreen();
    const banner = await screen.findByTestId("org-banner");
    expect(banner.dataset.state).toBe("expired");
    expect(banner.textContent).toContain(probes.img);
    expect(screen.getByTestId("org-error").textContent).toContain(probes.iframe);
    expect(container.querySelector("img, iframe, script, svg, object, embed")).toBeNull();
    expect((window as unknown as { __xss?: number }).__xss).toBeUndefined();
  });
});
